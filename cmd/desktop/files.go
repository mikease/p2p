package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"virtual-lan/client/filetransfer"
	"virtual-lan/control/protocol"
	"virtual-lan/control/social"
)

const filePickLifetime = 5 * time.Minute

type pickedFile struct {
	Path     string
	Manifest filetransfer.Manifest
	ModTime  time.Time
	Expires  time.Time
}

type fileJob struct {
	Direction       string
	Status          string
	PreviousStatus  string
	RoomID          string
	SourcePath      string
	SourceModTime   time.Time
	Destination     string
	Endpoint        string
	Manifest        filetransfer.Manifest
	CompletedBytes  int64
	CompletedChunks int
	BytesPerSecond  float64
	Error           string
	Cancel          context.CancelFunc
	RemoveOnStop    bool
	Syncing         bool
	UpdatedAt       time.Time
}

type publicFileJob struct {
	Direction       string  `json:"direction"`
	Status          string  `json:"status"`
	CompletedBytes  int64   `json:"completed_bytes"`
	CompletedChunks int     `json:"completed_chunks"`
	BytesPerSecond  float64 `json:"bytes_per_second"`
	ETASeconds      int64   `json:"eta_seconds,omitempty"`
	Error           string  `json:"error,omitempty"`
}

type publicFileTransfer struct {
	social.FileTransferView
	Local         *publicFileJob `json:"local,omitempty"`
	TransportPath string         `json:"transport_path"`
}

func (d *Desktop) listFiles(w http.ResponseWriter, r *http.Request) {
	transfers, err := d.fetchFileTransfers(r.Context())
	if err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	status, _ := d.readClientStatus("")
	result := make([]publicFileTransfer, 0, len(transfers))
	roomID := strings.TrimSpace(r.URL.Query().Get("room_id"))
	for _, transfer := range transfers {
		d.applyFileEvent(transfer)
		d.scheduleAutomaticFileAccept(transfer)
		if transfer.Status == "accepted" {
			d.syncFileCompletion(transfer.ID)
		}
		if transfer.Status == "proposed" || transfer.Status == "accepted" {
			d.syncFileCancellation(transfer.ID)
		}
		if roomID == "" || transfer.RoomID == roomID {
			result = append(result, d.publicFileTransferWithStatus(transfer, status))
		}
	}
	writeLocalJSON(w, http.StatusOK, map[string]any{"transfers": result})
}

func (d *Desktop) pickFile(w http.ResponseWriter, _ *http.Request) {
	path, err := chooseSourceFile()
	if err != nil {
		writeLocalError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if path == "" {
		writeLocalJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
		return
	}
	manifest, modTime, err := filetransfer.Inspect(path)
	if err != nil {
		writeLocalError(w, http.StatusBadRequest, "无法读取所选文件，文件必须为 1 字节至 4 GiB 的普通文件")
		return
	}
	selectionID, err := newCredential()
	if err != nil {
		writeLocalError(w, http.StatusInternalServerError, "无法创建文件选择凭据")
		return
	}
	d.fileMu.Lock()
	now := time.Now()
	for id, picked := range d.filePicks {
		if now.After(picked.Expires) {
			delete(d.filePicks, id)
		}
	}
	d.filePicks[selectionID] = pickedFile{Path: path, Manifest: manifest, ModTime: modTime, Expires: now.Add(filePickLifetime)}
	d.fileMu.Unlock()
	writeLocalJSON(w, http.StatusOK, map[string]any{
		"selection_id": selectionID, "file_name": manifest.FileName, "size": manifest.Size, "sha256": manifest.SHA256,
	})
}

func (d *Desktop) proposeFile(w http.ResponseWriter, r *http.Request) {
	var request struct {
		RoomID      string `json:"room_id"`
		RecipientID string `json:"recipient_id"`
		SelectionID string `json:"selection_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.RoomID == "" || request.RecipientID == "" || request.SelectionID == "" {
		return
	}
	d.fileMu.Lock()
	picked, exists := d.filePicks[request.SelectionID]
	if exists && time.Now().After(picked.Expires) {
		delete(d.filePicks, request.SelectionID)
		exists = false
	}
	d.fileMu.Unlock()
	if !exists {
		writeLocalError(w, http.StatusBadRequest, "文件选择已失效，请重新选择")
		return
	}
	_, room, err := d.chatRoom(r.Context(), request.RoomID)
	if err != nil || !roomContainsUser(room, request.RecipientID) {
		writeLocalError(w, http.StatusForbidden, "接收者不是当前房间成员")
		return
	}
	status, err := d.readClientStatus(request.RoomID)
	if err != nil {
		writeLocalError(w, http.StatusConflict, err.Error())
		return
	}
	port, err := d.fileServer.Listen(status.VirtualIP)
	if err != nil {
		writeLocalError(w, http.StatusConflict, "无法在虚拟网卡上启动文件服务: "+err.Error())
		return
	}
	token, err := filetransfer.NewAccessToken()
	if err != nil {
		writeLocalError(w, http.StatusInternalServerError, "无法创建文件访问凭据")
		return
	}
	proposal := social.FileProposal{
		RecipientID: request.RecipientID, SenderNodeID: status.NodeID, FileName: picked.Manifest.FileName,
		Size: picked.Manifest.Size, SHA256: picked.Manifest.SHA256, ChunkSize: picked.Manifest.ChunkSize,
		SenderPort: port, AccessToken: token,
	}
	var transfer social.FileTransferView
	if err := d.socialJSON(r.Context(), http.MethodPost, "/v1/social/rooms/"+url.PathEscape(request.RoomID)+"/files", proposal, &transfer); err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	manifest := picked.Manifest
	manifest.TransferID = transfer.ID
	manifest.AccessToken = token
	if err := d.fileServer.AddOffer(filetransfer.Source{Manifest: manifest, Path: picked.Path, ModTime: picked.ModTime}); err != nil {
		_, _ = d.updateFileTransfer(context.Background(), transfer.ID, "cancel")
		writeLocalError(w, http.StatusConflict, "源文件在发送前发生变化，请重新选择")
		return
	}
	d.fileMu.Lock()
	delete(d.filePicks, request.SelectionID)
	d.fileJobs[transfer.ID] = &fileJob{
		Direction: "outgoing", Status: "waiting", RoomID: transfer.RoomID, Manifest: manifest,
		SourcePath: picked.Path, SourceModTime: picked.ModTime, UpdatedAt: time.Now().UTC(),
	}
	persistErr := d.persistFileJobsLocked()
	d.fileMu.Unlock()
	if persistErr != nil {
		d.fileServer.RemoveOffer(transfer.ID)
		_, _ = d.updateFileTransfer(context.Background(), transfer.ID, "cancel")
		d.fileMu.Lock()
		delete(d.fileJobs, transfer.ID)
		d.fileMu.Unlock()
		writeLocalError(w, http.StatusInternalServerError, "无法安全保存文件任务，请检查磁盘权限")
		return
	}
	writeLocalJSON(w, http.StatusCreated, d.publicFileTransfer(transfer))
}

func (d *Desktop) acceptFile(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TransferID  string `json:"transfer_id"`
		Destination string `json:"destination,omitempty"`
		Confirmed   bool   `json:"confirmed,omitempty"`
	}
	if !decodeLocalJSON(w, r, &request) || request.TransferID == "" {
		return
	}
	transfer, err := d.findFileTransfer(r.Context(), request.TransferID)
	if err != nil {
		writeLocalError(w, http.StatusNotFound, err.Error())
		return
	}
	if transfer.Status != "proposed" {
		writeLocalError(w, http.StatusConflict, "该文件邀请已处理")
		return
	}
	destination := strings.TrimSpace(request.Destination)
	if destination != "" && !request.Confirmed {
		writeLocalError(w, http.StatusBadRequest, "指定保存路径需要明确确认")
		return
	}
	if destination == "" {
		destination, err = chooseDestinationFile(transfer.FileName)
		if err != nil {
			writeLocalError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if destination == "" {
			writeLocalJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
			return
		}
	}
	accepted, err := d.acceptFileTransfer(r.Context(), transfer, destination)
	if err != nil {
		writeLocalError(w, http.StatusConflict, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, d.publicFileTransfer(accepted))
}

func (d *Desktop) acceptFileTransfer(ctx context.Context, transfer social.FileTransferView, destination string) (social.FileTransferView, error) {
	destination, err := filetransfer.ValidateDestination(destination)
	if err != nil {
		return social.FileTransferView{}, err
	}
	status, err := d.readClientStatus(transfer.RoomID)
	if err != nil {
		return social.FileTransferView{}, err
	}
	peerIP := peerVirtualIP(status, transfer.SenderNodeID)
	if peerIP == "" {
		return social.FileTransferView{}, errors.New("发送方当前不在线或虚拟路由尚未就绪")
	}
	job := &fileJob{Direction: "incoming", Status: "accepting", RoomID: transfer.RoomID, Destination: destination,
		Endpoint: net.JoinHostPort(peerIP, fmt.Sprint(transfer.SenderPort)), Manifest: manifestFromTransfer(transfer), UpdatedAt: time.Now().UTC()}
	if !d.reserveIncomingJob(transfer.ID, job) {
		return social.FileTransferView{}, errors.New("最多同时接收两个文件")
	}
	accepted, err := d.updateFileTransfer(ctx, transfer.ID, "accept")
	if err != nil {
		d.releaseReservedIncomingJob(transfer.ID, job)
		return social.FileTransferView{}, err
	}
	d.fileMu.Lock()
	if d.fileJobs[accepted.ID] != job || job.Status != "accepting" {
		d.fileMu.Unlock()
		return social.FileTransferView{}, errors.New("传输在接受期间已被取消")
	}
	job.Status = "transferring"
	job.Endpoint = net.JoinHostPort(peerIP, fmt.Sprint(accepted.SenderPort))
	job.Manifest = manifestFromTransfer(accepted)
	job.UpdatedAt = time.Now().UTC()
	persistErr := d.persistFileJobsLocked()
	d.fileMu.Unlock()
	if persistErr != nil {
		_, _ = d.updateFileTransfer(context.Background(), accepted.ID, "cancel")
		d.fileMu.Lock()
		delete(d.fileJobs, accepted.ID)
		d.fileMu.Unlock()
		return social.FileTransferView{}, errors.New("无法安全保存接收任务，已撤销本次传输")
	}
	d.startFileReceive(accepted.ID)
	return accepted, nil
}

func (d *Desktop) scheduleAutomaticFileAccept(transfer social.FileTransferView) {
	d.mu.Lock()
	userID := d.config.UserID
	d.mu.Unlock()
	if transfer.Status != "proposed" || transfer.Recipient.ID != userID || transfer.Sender.ID == userID {
		return
	}
	d.fileMu.Lock()
	if _, running := d.fileAccepting[transfer.ID]; running {
		d.fileMu.Unlock()
		return
	}
	d.fileAccepting[transfer.ID] = struct{}{}
	d.fileMu.Unlock()
	go func() {
		defer func() {
			d.fileMu.Lock()
			delete(d.fileAccepting, transfer.ID)
			d.fileMu.Unlock()
		}()
		destination, err := automaticFileDestination(transfer.FileName)
		if err == nil {
			_, err = d.acceptFileTransfer(context.Background(), transfer, destination)
		}
		if err != nil && d.logger != nil {
			d.logger.Printf("automatic file receive %s: %v", transfer.ID, err)
		}
	}()
}

func automaticFileDestination(fileName string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return automaticFileDestinationIn(filepath.Join(home, "Downloads", "Virtual LAN"), fileName)
}

func automaticFileDestinationIn(dir, fileName string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := filepath.Base(strings.TrimSpace(fileName))
	if name == "." || name == "" {
		name = "received-file"
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for index := 0; ; index++ {
		candidateName := name
		if index > 0 {
			candidateName = fmt.Sprintf("%s (%d)%s", base, index, ext)
		}
		candidate := filepath.Join(dir, candidateName)
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
	}
}

func (d *Desktop) rejectFile(w http.ResponseWriter, r *http.Request) {
	transferID, ok := decodeTransferID(w, r)
	if !ok {
		return
	}
	transfer, err := d.updateFileTransfer(r.Context(), transferID, "reject")
	if err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeLocalJSON(w, http.StatusOK, d.publicFileTransfer(transfer))
}

func (d *Desktop) pauseFile(w http.ResponseWriter, r *http.Request) {
	transferID, ok := decodeTransferID(w, r)
	if !ok {
		return
	}
	d.fileMu.Lock()
	job := d.fileJobs[transferID]
	if job == nil || job.Direction != "incoming" || job.Status != "transferring" {
		d.fileMu.Unlock()
		writeLocalError(w, http.StatusConflict, "该传输当前不能暂停")
		return
	}
	job.Status = "paused"
	job.Error = ""
	job.UpdatedAt = time.Now().UTC()
	cancel := job.Cancel
	d.persistFileJobsLockedLogged()
	d.fileMu.Unlock()
	if cancel != nil {
		cancel()
	}
	writeLocalJSON(w, http.StatusOK, map[string]string{"status": "paused"})
}

func (d *Desktop) resumeFile(w http.ResponseWriter, r *http.Request) {
	transferID, ok := decodeTransferID(w, r)
	if !ok {
		return
	}
	transfer, err := d.findFileTransfer(r.Context(), transferID)
	if err != nil || transfer.Status != "accepted" {
		writeLocalError(w, http.StatusConflict, "该传输已不能继续")
		return
	}
	status, err := d.readClientStatus(transfer.RoomID)
	if err != nil {
		writeLocalError(w, http.StatusConflict, err.Error())
		return
	}
	peerIP := peerVirtualIP(status, transfer.SenderNodeID)
	if peerIP == "" {
		writeLocalError(w, http.StatusConflict, "发送方当前不在线或虚拟路由尚未就绪")
		return
	}
	d.fileMu.Lock()
	job := d.fileJobs[transferID]
	if job == nil || job.Direction != "incoming" || (job.Status != "paused" && job.Status != "failed") {
		d.fileMu.Unlock()
		writeLocalError(w, http.StatusConflict, "该传输当前不能继续")
		return
	}
	active := 0
	for id, candidate := range d.fileJobs {
		if id != transferID && candidate.Direction == "incoming" && (candidate.Status == "accepting" || candidate.Status == "transferring") {
			active++
		}
	}
	if active >= 2 {
		d.fileMu.Unlock()
		writeLocalError(w, http.StatusTooManyRequests, "最多同时接收两个文件")
		return
	}
	job.Status = "transferring"
	job.Error = ""
	job.Endpoint = net.JoinHostPort(peerIP, fmt.Sprint(transfer.SenderPort))
	job.Manifest = manifestFromTransfer(transfer)
	job.UpdatedAt = time.Now().UTC()
	if err := d.persistFileJobsLocked(); err != nil {
		job.Status = "paused"
		d.fileMu.Unlock()
		writeLocalError(w, http.StatusInternalServerError, "无法安全保存任务状态")
		return
	}
	d.fileMu.Unlock()
	d.startFileReceive(transferID)
	writeLocalJSON(w, http.StatusOK, map[string]string{"status": "transferring"})
}

func (d *Desktop) cancelFile(w http.ResponseWriter, r *http.Request) {
	transferID, ok := decodeTransferID(w, r)
	if !ok {
		return
	}
	d.beginLocalFileCancellation(transferID)
	transfer, err := d.updateFileTransfer(r.Context(), transferID, "cancel")
	if err != nil {
		writeLocalError(w, http.StatusBadGateway, err.Error())
		return
	}
	d.applyFileEvent(transfer)
	writeLocalJSON(w, http.StatusOK, d.publicFileTransfer(transfer))
}

func (d *Desktop) startFileReceive(transferID string) {
	d.fileMu.Lock()
	job := d.fileJobs[transferID]
	if job == nil || job.Status != "transferring" {
		d.fileMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	job.Cancel = cancel
	endpoint, manifest, destination := job.Endpoint, job.Manifest, job.Destination
	d.fileMu.Unlock()

	go func() {
		err := filetransfer.Receive(ctx, endpoint, manifest, destination, filetransfer.ReceiveOptions{
			AllowOverwrite: true,
			Progress: func(progress filetransfer.Progress) {
				d.fileMu.Lock()
				if current := d.fileJobs[transferID]; current != nil {
					current.CompletedBytes = progress.CompletedBytes
					current.CompletedChunks = progress.CompletedChunks
					current.BytesPerSecond = progress.BytesPerSecond
				}
				d.fileMu.Unlock()
			},
		})
		d.fileMu.Lock()
		current := d.fileJobs[transferID]
		if current == nil {
			d.fileMu.Unlock()
			return
		}
		current.Cancel = nil
		removePartial := current.RemoveOnStop
		if err == nil {
			current.Status = "completed"
			current.Error = ""
		} else if !errors.Is(err, context.Canceled) {
			current.Status = "failed"
			current.Error = friendlyTransferError(err)
		}
		current.UpdatedAt = time.Now().UTC()
		d.persistFileJobsLockedLogged()
		terminal := current.Status == "cancelled"
		d.fileMu.Unlock()
		if removePartial {
			_ = filetransfer.RemovePartial(destination)
		}
		if terminal {
			d.fileMu.Lock()
			delete(d.fileJobs, transferID)
			d.persistFileJobsLockedLogged()
			d.fileMu.Unlock()
		}
		if err == nil {
			d.syncFileCompletion(transferID)
		}
	}()
}

func (d *Desktop) syncFileCompletion(transferID string) {
	d.fileMu.Lock()
	job := d.fileJobs[transferID]
	if job == nil || job.Direction != "incoming" || job.Status != "completed" || job.Syncing {
		d.fileMu.Unlock()
		return
	}
	job.Syncing = true
	d.fileMu.Unlock()
	go func() {
		transfer, err := d.updateFileTransfer(context.Background(), transferID, "complete")
		d.fileMu.Lock()
		if current := d.fileJobs[transferID]; current != nil {
			current.Syncing = false
			if err != nil {
				current.Error = "文件已保存，但完成状态同步失败；保持在线后将自动重试"
			} else {
				current.Error = ""
			}
			current.UpdatedAt = time.Now().UTC()
			d.persistFileJobsLockedLogged()
		}
		d.fileMu.Unlock()
		if err == nil {
			d.applyFileEvent(transfer)
		}
		if err != nil && d.logger != nil {
			d.logger.Printf("mark file transfer %s complete: %v", transferID, err)
		}
	}()
}

func (d *Desktop) syncFileCancellation(transferID string) {
	d.fileMu.Lock()
	job := d.fileJobs[transferID]
	if job == nil || job.Status != "cancel_pending" || job.Syncing {
		d.fileMu.Unlock()
		return
	}
	job.Syncing = true
	d.fileMu.Unlock()
	go func() {
		transfer, err := d.updateFileTransfer(context.Background(), transferID, "cancel")
		d.fileMu.Lock()
		if current := d.fileJobs[transferID]; current != nil {
			current.Syncing = false
			if err != nil {
				current.Error = "取消状态同步失败；保持在线后将自动重试"
			}
			current.UpdatedAt = time.Now().UTC()
			d.persistFileJobsLockedLogged()
		}
		d.fileMu.Unlock()
		if err == nil {
			d.applyFileEvent(transfer)
		}
	}()
}

func (d *Desktop) beginLocalFileCancellation(transferID string) {
	d.fileMu.Lock()
	job := d.fileJobs[transferID]
	var cancel context.CancelFunc
	var destination string
	removeNow := true
	if job != nil {
		job.Status = "cancel_pending"
		job.Error = ""
		job.UpdatedAt = time.Now().UTC()
		cancel, destination = job.Cancel, job.Destination
		if cancel != nil {
			job.RemoveOnStop = true
			removeNow = false
		}
		d.persistFileJobsLockedLogged()
	}
	d.fileMu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.fileServer.RemoveOffer(transferID)
	if removeNow && destination != "" {
		_ = filetransfer.RemovePartial(destination)
	}
}

func (d *Desktop) cancelLocalFile(transferID string, removePartial bool) {
	d.fileMu.Lock()
	job := d.fileJobs[transferID]
	if job != nil {
		job.Status = "cancelled"
		job.Error = ""
		job.UpdatedAt = time.Now().UTC()
	}
	var cancel context.CancelFunc
	var destination string
	removeNow := removePartial
	if job != nil {
		cancel, destination = job.Cancel, job.Destination
		if removePartial && cancel != nil {
			job.RemoveOnStop = true
			removeNow = false
		}
		d.persistFileJobsLockedLogged()
		if cancel == nil {
			delete(d.fileJobs, transferID)
			d.persistFileJobsLockedLogged()
		}
	}
	d.fileMu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.fileServer.RemoveOffer(transferID)
	if removeNow && destination != "" {
		_ = filetransfer.RemovePartial(destination)
	}
}

func (d *Desktop) pauseFileTransfersForNetwork() {
	d.fileMu.Lock()
	var cancels []context.CancelFunc
	for _, job := range d.fileJobs {
		if job.Direction == "incoming" && job.Status == "transferring" {
			job.Status = "paused"
			job.Error = "全局虚拟网络已断开，重新连接后可继续"
			job.UpdatedAt = time.Now().UTC()
			if job.Cancel != nil {
				cancels = append(cancels, job.Cancel)
			}
		} else if job.Direction == "outgoing" && (job.Status == "waiting" || job.Status == "accepted") {
			job.PreviousStatus = job.Status
			job.Status = "paused"
			job.Error = "全局虚拟网络已断开，重新连接后会自动恢复"
			job.UpdatedAt = time.Now().UTC()
		}
	}
	d.persistFileJobsLockedLogged()
	d.fileMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	_ = d.fileServer.Close()
}

func (d *Desktop) restoreFileOffers(roomID string) {
	var status protocol.ClientStatus
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		status, err = d.readClientStatus(roomID)
		if err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		return
	}
	if _, err := d.fileServer.Listen(status.VirtualIP); err != nil {
		return
	}
	d.mu.Lock()
	connected := d.network.Status == "connected" && d.network.RoomID == protocol.GlobalNetworkID
	d.mu.Unlock()
	if !connected {
		_ = d.fileServer.Close()
		return
	}
	d.fileMu.Lock()
	type pendingOffer struct {
		id     string
		source filetransfer.Source
	}
	offers := make([]pendingOffer, 0)
	for id, job := range d.fileJobs {
		if job.Direction == "outgoing" && (roomID == "" || job.RoomID == roomID) && job.Status == "paused" && job.SourcePath != "" {
			offers = append(offers, pendingOffer{id: id, source: filetransfer.Source{Manifest: job.Manifest, Path: job.SourcePath, ModTime: job.SourceModTime}})
		}
	}
	d.fileMu.Unlock()
	for _, offer := range offers {
		err := d.fileServer.AddOffer(offer.source)
		d.fileMu.Lock()
		if job := d.fileJobs[offer.id]; job != nil && job.Status == "paused" {
			if err != nil {
				job.Status = "failed"
				job.Error = "源文件已不可用，请取消后重新发送"
			} else {
				job.Status = job.PreviousStatus
				if job.Status == "" {
					job.Status = "waiting"
				}
				job.Error = ""
			}
			job.UpdatedAt = time.Now().UTC()
			d.persistFileJobsLockedLogged()
		}
		d.fileMu.Unlock()
	}
}

func (d *Desktop) applyFileEvent(transfer social.FileTransferView) {
	d.fileMu.Lock()
	job := d.fileJobs[transfer.ID]
	if job != nil && (transfer.Status == "proposed" || transfer.Status == "accepted") {
		job.RoomID = transfer.RoomID
		job.Manifest = manifestFromTransfer(transfer)
		if job.PreviousStatus == "accepting" {
			if transfer.Status == "proposed" {
				delete(d.fileJobs, transfer.ID)
				job = nil
			} else {
				job.PreviousStatus = "accepted"
			}
		} else if job.Direction == "outgoing" {
			if job.Status == "paused" || job.Status == "failed" || job.Status == "cancel_pending" {
				job.PreviousStatus = transfer.Status
			} else if transfer.Status == "proposed" {
				job.Status = "waiting"
			} else {
				job.Status = transfer.Status
			}
		}
		if job != nil {
			job.UpdatedAt = time.Now().UTC()
		}
		d.persistFileJobsLockedLogged()
	}
	d.fileMu.Unlock()
	if transfer.Status == "rejected" || transfer.Status == "cancelled" || transfer.Status == "completed" {
		d.fileServer.RemoveOffer(transfer.ID)
		if transfer.Status == "cancelled" {
			d.cancelLocalFile(transfer.ID, true)
		} else {
			d.fileMu.Lock()
			delete(d.fileJobs, transfer.ID)
			d.persistFileJobsLockedLogged()
			d.fileMu.Unlock()
		}
	}
}

func (d *Desktop) publicFileTransfer(transfer social.FileTransferView) publicFileTransfer {
	status, _ := d.readClientStatus("")
	return d.publicFileTransferWithStatus(transfer, status)
}

func (d *Desktop) publicFileTransferWithStatus(transfer social.FileTransferView, status protocol.ClientStatus) publicFileTransfer {
	transfer.AccessToken = ""
	transportPath := d.fileTransportPath(transfer, status)
	d.fileMu.Lock()
	job := d.fileJobs[transfer.ID]
	var local *publicFileJob
	if job != nil {
		eta := int64(0)
		if job.BytesPerSecond > 0 && job.CompletedBytes < transfer.Size {
			eta = int64(math.Ceil(float64(transfer.Size-job.CompletedBytes) / job.BytesPerSecond))
		}
		local = &publicFileJob{
			Direction: job.Direction, Status: job.Status, CompletedBytes: job.CompletedBytes,
			CompletedChunks: job.CompletedChunks, BytesPerSecond: job.BytesPerSecond, ETASeconds: eta, Error: job.Error,
		}
	}
	d.fileMu.Unlock()
	return publicFileTransfer{FileTransferView: transfer, Local: local, TransportPath: transportPath}
}

func (d *Desktop) fileTransportPath(transfer social.FileTransferView, status protocol.ClientStatus) string {
	if status.RoomID != protocol.GlobalNetworkID || status.NodeID == "" {
		return "offline"
	}
	d.mu.Lock()
	userID := d.config.UserID
	d.mu.Unlock()
	peerNodeID := transfer.SenderNodeID
	if transfer.Sender.ID == userID {
		peerNodeID = transfer.RecipientNodeID
	}
	peerOnline := false
	for _, peer := range status.Peers {
		if peer.NodeID == peerNodeID {
			peerOnline = !peer.UpdatedAt.IsZero() || status.PeerPaths[peerNodeID] != protocol.PeerPathOffline
			break
		}
	}
	if !peerOnline {
		return "offline"
	}
	if path := status.PeerPaths[peerNodeID]; path != "" {
		return path
	}
	for _, nodeID := range status.DirectPeers {
		if nodeID == peerNodeID {
			return protocol.PeerPathP2P
		}
	}
	if status.UDPRelayReady {
		return protocol.PeerPathUDPRelay
	}
	if status.WSSRelayReady || status.RelayAvailable {
		return protocol.PeerPathWSSRelay
	}
	return "unavailable"
}

func (d *Desktop) reserveIncomingJob(transferID string, job *fileJob) bool {
	d.fileMu.Lock()
	defer d.fileMu.Unlock()
	if _, exists := d.fileJobs[transferID]; exists {
		return false
	}
	active := 0
	for _, existing := range d.fileJobs {
		if existing.Direction == "incoming" && (existing.Status == "accepting" || existing.Status == "transferring") {
			active++
		}
	}
	if active >= 2 {
		return false
	}
	d.fileJobs[transferID] = job
	return true
}

func (d *Desktop) releaseReservedIncomingJob(transferID string, job *fileJob) {
	d.fileMu.Lock()
	if d.fileJobs[transferID] == job && job.Status == "accepting" {
		delete(d.fileJobs, transferID)
	}
	d.fileMu.Unlock()
}

func (d *Desktop) fetchFileTransfers(ctx context.Context) ([]social.FileTransferView, error) {
	var response struct {
		Transfers []social.FileTransferView `json:"transfers"`
	}
	if err := d.socialJSON(ctx, http.MethodGet, "/v1/social/files", nil, &response); err != nil {
		return nil, err
	}
	return response.Transfers, nil
}

func (d *Desktop) findFileTransfer(ctx context.Context, transferID string) (social.FileTransferView, error) {
	transfers, err := d.fetchFileTransfers(ctx)
	if err != nil {
		return social.FileTransferView{}, err
	}
	for _, transfer := range transfers {
		if transfer.ID == transferID {
			return transfer, nil
		}
	}
	return social.FileTransferView{}, errors.New("找不到该文件传输")
}

func (d *Desktop) updateFileTransfer(ctx context.Context, transferID, action string) (social.FileTransferView, error) {
	var transfer social.FileTransferView
	path := "/v1/social/files/" + url.PathEscape(transferID) + "/" + url.PathEscape(action)
	if err := d.socialJSON(ctx, http.MethodPost, path, map[string]any{}, &transfer); err != nil {
		return social.FileTransferView{}, err
	}
	return transfer, nil
}

func (d *Desktop) readClientStatus(roomID string) (protocol.ClientStatus, error) {
	d.mu.Lock()
	statusPath := d.statusFile
	network := d.network
	d.mu.Unlock()
	if statusPath == "" || network.Status != "connected" {
		return protocol.ClientStatus{}, errors.New("全局虚拟网络尚未连接")
	}
	encoded, err := os.ReadFile(statusPath)
	if err != nil {
		return protocol.ClientStatus{}, errors.New("虚拟路由尚未就绪，请稍后重试")
	}
	var status protocol.ClientStatus
	if err := json.Unmarshal(encoded, &status); err != nil || status.NodeID == "" || net.ParseIP(status.VirtualIP) == nil || time.Since(status.UpdatedAt) > 8*time.Second {
		return protocol.ClientStatus{}, errors.New("虚拟路由状态已失效，请重新连接全局网络")
	}
	if status.RoomID != protocol.GlobalNetworkID {
		return protocol.ClientStatus{}, errors.New("当前客户端仍在使用旧版房间网络，请更新并重新连接")
	}
	return status, nil
}

func manifestFromTransfer(transfer social.FileTransferView) filetransfer.Manifest {
	return filetransfer.Manifest{
		TransferID: transfer.ID, FileName: transfer.FileName, Size: transfer.Size, SHA256: transfer.SHA256,
		ChunkSize: transfer.ChunkSize, TotalChunks: transfer.TotalChunks, AccessToken: transfer.AccessToken,
	}
}

func peerVirtualIP(status protocol.ClientStatus, nodeID string) string {
	for _, peer := range status.Peers {
		if peer.NodeID == nodeID && net.ParseIP(peer.VirtualIP) != nil {
			return peer.VirtualIP
		}
	}
	return ""
}

func roomContainsUser(room social.RoomView, userID string) bool {
	for _, member := range room.Members {
		if member.User.ID == userID {
			return true
		}
	}
	return false
}

func decodeTransferID(w http.ResponseWriter, r *http.Request) (string, bool) {
	var request struct {
		TransferID string `json:"transfer_id"`
	}
	if !decodeLocalJSON(w, r, &request) || request.TransferID == "" {
		return "", false
	}
	return request.TransferID, true
}

func friendlyTransferError(err error) string {
	switch {
	case errors.Is(err, filetransfer.ErrUnauthorized):
		return "发送授权已失效"
	case errors.Is(err, filetransfer.ErrSourceChanged):
		return "发送方文件已发生变化"
	case errors.Is(err, filetransfer.ErrHashMismatch):
		return "文件完整性校验失败"
	default:
		return err.Error()
	}
}

func (d *Desktop) restoreFileJobs(records []filetransfer.JobRecord) {
	cleaned := false
	for _, record := range records {
		manifest := record.Manifest
		manifest.AccessToken = record.AccessToken
		status := record.Status
		previous := record.PreviousStatus
		if status == "transferring" {
			status = "paused"
			previous = "accepted"
		}
		if status == "accepting" {
			status = "paused"
			previous = "accepting"
		}
		if record.Direction == "outgoing" && (status == "waiting" || status == "accepted") {
			previous = status
			status = "paused"
		}
		if status == "cancel_pending" && record.Destination != "" {
			_ = filetransfer.RemovePartial(record.Destination)
		}
		if status == "cancelled" {
			if record.Destination != "" {
				_ = filetransfer.RemovePartial(record.Destination)
			}
			cleaned = true
			continue
		}
		d.fileJobs[record.TransferID] = &fileJob{
			Direction: record.Direction, Status: status, PreviousStatus: previous, RoomID: record.RoomID,
			SourcePath: record.SourcePath, SourceModTime: record.SourceModTime, Destination: record.Destination,
			Manifest: manifest, CompletedBytes: record.CompletedBytes, CompletedChunks: record.CompletedChunks,
			UpdatedAt: record.UpdatedAt,
		}
	}
	if cleaned {
		d.persistFileJobsLockedLogged()
	}
}

func (d *Desktop) persistFileJobsLocked() error {
	if d.fileJobStore == nil {
		return nil
	}
	ids := make([]string, 0, len(d.fileJobs))
	for id := range d.fileJobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	records := make([]filetransfer.JobRecord, 0, len(ids))
	for _, id := range ids {
		job := d.fileJobs[id]
		if job == nil || job.Status == "rejected" {
			continue
		}
		updatedAt := job.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = time.Now().UTC()
		}
		records = append(records, filetransfer.JobRecord{
			TransferID: id, Direction: job.Direction, Status: job.Status, PreviousStatus: job.PreviousStatus,
			RoomID: job.RoomID, SourcePath: job.SourcePath, SourceModTime: job.SourceModTime,
			Destination: job.Destination, Manifest: job.Manifest, AccessToken: job.Manifest.AccessToken,
			CompletedBytes: job.CompletedBytes, CompletedChunks: job.CompletedChunks, UpdatedAt: updatedAt,
		})
	}
	return d.fileJobStore.Replace(records)
}

func (d *Desktop) persistFileJobsLockedLogged() {
	if err := d.persistFileJobsLocked(); err != nil && d.logger != nil {
		d.logger.Printf("persist encrypted file jobs: %v", err)
	}
}
