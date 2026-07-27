import { computed, reactive, ref } from 'vue'
import { backend } from '../services/backend'
import type { BootstrapState, RoomView, UserView, VoiceParticipant, VoiceSignal } from '../types'

type VoiceStatus = 'idle' | 'connecting' | 'outgoing' | 'incoming' | 'connected' | 'ending'
type PeerState = { user: VoiceParticipant; deviceID: string; pc: RTCPeerConnection; audio: HTMLAudioElement; connected: boolean }

export function useVoice(options: {
  getState: () => BootstrapState | null
  getRoom: () => RoomView | undefined
  selectRoom: (roomID: string) => void
  notify: (message: string) => void
}) {
  const state = reactive({
    status: 'idle' as VoiceStatus,
    callID: '', roomID: '', peerID: '', peerDeviceID: '', peerName: '', muted: false, speakerMuted: false,
    startedAt: 0, duration: '00:00', quality: '等待媒体连接', speaking: false,
    participants: [] as VoiceParticipant[], pendingPayload: null as VoiceSignal['payload'] | null,
    microphoneID: localStorage.getItem('voiceMicrophone') || '', speakerID: localStorage.getItem('voiceSpeaker') || '',
  })
  const microphones = ref<MediaDeviceInfo[]>([])
  const speakers = ref<MediaDeviceInfo[]>([])
  const remoteAudio = ref<HTMLAudioElement | null>(null)
  const peers = new Map<string, PeerState>()
  const pendingMesh = new Map<string, VoiceSignal>()
  let localStream: MediaStream | null = null
  let statsTimer = 0
  let callTimer = 0

  const active = computed(() => state.status !== 'idle')
  const connected = computed(() => state.status === 'connected')
  const incoming = computed(() => state.status === 'incoming')
  const statusLabel = computed(() => ({ idle: '语音空闲', connecting: '正在建立加密音频', outgoing: '等待成员接听', incoming: '收到语音邀请', connected: '通话中', ending: '正在结束通话' })[state.status])

  function newID(prefix: string) { return `${prefix}_${crypto.randomUUID().replaceAll('-', '')}` }
  function me(): VoiceParticipant | null {
    const user = options.getState()?.snapshot?.me
    return user ? { id: user.id, display_name: user.display_name } : null
  }
  function participant(user: UserView): VoiceParticipant { return { id: user.id, display_name: user.display_name } }

  async function refreshDevices() {
    if (!navigator.mediaDevices?.enumerateDevices) return
    const devices = await navigator.mediaDevices.enumerateDevices()
    microphones.value = devices.filter(device => device.kind === 'audioinput')
    speakers.value = devices.filter(device => device.kind === 'audiooutput')
    if (state.microphoneID && !microphones.value.some(device => device.deviceId === state.microphoneID)) state.microphoneID = ''
    if (state.speakerID && !speakers.value.some(device => device.deviceId === state.speakerID)) state.speakerID = ''
    await applySpeaker()
  }

  async function acquireStream() {
    if (!navigator.mediaDevices?.getUserMedia) throw new Error('当前系统不支持麦克风采集')
    const stream = await navigator.mediaDevices.getUserMedia({ video: false, audio: { deviceId: state.microphoneID ? { exact: state.microphoneID } : undefined, channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true } })
    await refreshDevices()
    return stream
  }

  function createPeer(user: VoiceParticipant, deviceID = '') {
    if (!localStream) throw new Error('麦克风尚未就绪')
    peers.get(user.id)?.pc.close()
    peers.get(user.id)?.audio.remove()
    const pc = new RTCPeerConnection({ iceServers: [], bundlePolicy: 'max-bundle', rtcpMuxPolicy: 'require' })
    localStream.getAudioTracks().forEach(track => pc.addTrack(track, localStream!))
    const audio = new Audio()
    audio.autoplay = true
    audio.muted = state.speakerMuted
    pc.ontrack = event => { audio.srcObject = event.streams[0] || new MediaStream([event.track]); void audio.play().catch(() => undefined) }
    const entry: PeerState = { user, deviceID, pc, audio, connected: false }
    peers.set(user.id, entry)
    pc.onconnectionstatechange = () => {
      if (peers.get(user.id)?.pc !== pc) return
      if (pc.connectionState === 'connected') {
        entry.connected = true
        state.status = 'connected'
        state.startedAt ||= Date.now()
        window.clearTimeout(callTimer)
        startStats()
      } else if (pc.connectionState === 'failed' || pc.connectionState === 'closed') {
        removePeer(user.id)
        if (!peers.size) finish('语音媒体连接已断开', false)
      }
    }
    return entry
  }

  function removePeer(userID: string) {
    const entry = peers.get(userID)
    if (!entry) return
    entry.pc.close(); entry.audio.srcObject = null; entry.audio.remove(); peers.delete(userID)
  }

  function waitForIce(pc: RTCPeerConnection) {
    if (pc.iceGatheringState === 'complete') return Promise.resolve()
    return new Promise<void>((resolve, reject) => {
      const timeout = window.setTimeout(() => { cleanup(); reject(new Error('无法在虚拟网卡上收集语音地址')) }, 7000)
      const changed = () => { if (pc.iceGatheringState === 'complete') { cleanup(); resolve() } }
      const cleanup = () => { window.clearTimeout(timeout); pc.removeEventListener('icegatheringstatechange', changed) }
      pc.addEventListener('icegatheringstatechange', changed)
    })
  }

  function virtualDescription(description: RTCSessionDescription | null): RTCSessionDescriptionInit {
    const virtualIP = options.getState()?.network.virtual_ip
    if (!description?.sdp || !virtualIP || !/^\d{1,3}(\.\d{1,3}){3}$/.test(virtualIP)) throw new Error('虚拟网卡地址尚未就绪')
    const seen = new Set<string>(); let candidates = 0; const lines: string[] = []
    for (const line of description.sdp.split(/\r?\n/)) {
      if (!line.startsWith('a=candidate:')) { lines.push(line); continue }
      const parts = line.split(/\s+/); const typeIndex = parts.indexOf('typ')
      if (parts.length < 8 || parts[2]?.toLowerCase() !== 'udp' || typeIndex < 0 || parts[typeIndex + 1] !== 'host') continue
      const key = `${parts[1]}:${parts[2]}:${parts[5]}`
      if (seen.has(key)) continue
      seen.add(key); parts[4] = virtualIP; candidates++; lines.push(parts.join(' '))
    }
    if (!candidates) throw new Error('系统没有提供可用于虚拟网卡的 UDP 语音端口')
    return { type: description.type, sdp: lines.join('\r\n') }
  }

  async function sendSignal(userID: string, kind: VoiceSignal['kind'], payload: VoiceSignal['payload'], deviceID = '') {
    const result = await backend.signalVoice({ room_id: state.roomID, recipient_id: userID, call_id: state.callID, recipient_device_id: deviceID || undefined, signal_id: newID('voice'), kind, payload })
    const peer = peers.get(userID)
    if (peer && result?.recipient_device_id) peer.deviceID = result.recipient_device_id
    return result
  }

  async function makeOffer(user: VoiceParticipant, mesh = false) {
    const entry = createPeer(user)
    await entry.pc.setLocalDescription(await entry.pc.createOffer({ offerToReceiveAudio: true }))
    await waitForIce(entry.pc)
    await sendSignal(user.id, 'invite', { description: virtualDescription(entry.pc.localDescription), participants: state.participants, group: state.participants.length > 2, mesh }, entry.deviceID)
  }

  async function startCall(user: UserView) { await startGroupCall([user]) }

  async function startGroupCall(users: UserView[]) {
    const room = options.getRoom(); const app = options.getState(); const self = me()
    const targets = users.filter((user, index) => user.id !== self?.id && users.findIndex(item => item.id === user.id) === index)
    if (!room || !self || state.status !== 'idle' || !targets.length) return
    if (app?.network.status !== 'connected' || app.network.room_id !== room.id) { options.notify('请先连接当前房间，再发起语音通话'); return }
    Object.assign(state, { status: 'connecting', callID: newID('call'), roomID: room.id, peerName: targets.length > 1 ? `群组语音（${targets.length + 1} 人）` : targets[0].display_name, participants: [self, ...targets.map(participant)], muted: false, speakerMuted: false, startedAt: 0, quality: '正在准备麦克风' })
    const callID = state.callID
    try {
      localStream = await acquireStream()
      if (state.callID !== callID) return
      state.status = 'outgoing'; state.quality = '邀请已加密发送'
      const results = await Promise.allSettled(targets.map(user => makeOffer(participant(user))))
      if (results.every(result => result.status === 'rejected')) throw new Error('所选成员当前无法接听')
      callTimer = window.setTimeout(() => { if (![...peers.values()].some(peer => peer.connected)) finish('成员暂未接听', true) }, 30000)
    } catch (error) { finish(error instanceof DOMException && error.name === 'NotAllowedError' ? '未获得麦克风权限' : errorMessage(error), false) }
  }

  async function answerInvite(signal: VoiceSignal) {
    if (!signal.payload.description) return
    const user = participant(signal.sender)
    const entry = createPeer(user, signal.sender_device_id)
    await entry.pc.setRemoteDescription(signal.payload.description)
    await entry.pc.setLocalDescription(await entry.pc.createAnswer())
    await waitForIce(entry.pc)
    await sendSignal(user.id, 'accept', { description: virtualDescription(entry.pc.localDescription), participants: state.participants, group: state.participants.length > 2 }, entry.deviceID)
  }

  async function acceptCall() {
    if (state.status !== 'incoming' || !state.pendingPayload?.description) return
    state.status = 'connecting'; const callID = state.callID
    try {
      localStream = await acquireStream()
      if (state.callID !== callID) return
      const primary: VoiceSignal = { id: '', room_id: state.roomID, recipient_id: '', recipient_device_id: '', sender_device_id: state.peerDeviceID, call_id: state.callID, kind: 'invite', sender: { id: state.peerID, username: '', display_name: state.peerName, online: true }, payload: state.pendingPayload }
      state.pendingPayload = null
      await answerInvite(primary)
      for (const signal of pendingMesh.values()) await answerInvite(signal)
      pendingMesh.clear()
      const self = me()
      if (self) {
        const initiations = state.participants.filter(user => user.id !== state.peerID && user.id !== self.id && self.id < user.id)
        await Promise.allSettled(initiations.map(user => makeOffer(user, true)))
      }
      callTimer = window.setTimeout(() => { if (![...peers.values()].some(peer => peer.connected)) finish('语音连接超时', true) }, 20000)
    } catch (error) {
      try { await sendSignal(state.peerID, 'reject', { reason: 'media_error' }, state.peerDeviceID) } catch { /* peer may be offline */ }
      finish(error instanceof DOMException && error.name === 'NotAllowedError' ? '未获得麦克风权限，已拒绝来电' : errorMessage(error), false)
    }
  }

  async function rejectCall() {
    if (state.status !== 'incoming') return
    try { await sendSignal(state.peerID, 'reject', { reason: 'declined' }, state.peerDeviceID) } catch { /* peer may be offline */ }
    finish('已拒绝语音通话', false)
  }

  async function hangup() {
    if (state.status === 'idle') return
    await Promise.allSettled([...peers.values()].map(peer => sendSignal(peer.user.id, 'hangup', { reason: 'user_hangup' }, peer.deviceID)))
    finish('通话已结束', false)
  }

  async function handleSignal(signal: VoiceSignal) {
    if (!signal?.call_id || !signal.sender?.id || !signal.payload) return
    if (signal.kind === 'invite') {
      const app = options.getState(); const room = app?.snapshot?.rooms.find(item => item.id === signal.room_id); const member = room?.members.find(item => item.user.id === signal.sender.id)
      if (!room || !member || app?.network.status !== 'connected' || app.network.room_id !== room.id) return
      if (state.callID === signal.call_id && signal.payload.mesh) {
        if (!localStream || state.status === 'incoming') pendingMesh.set(signal.sender.id, signal)
        else try { await answerInvite(signal) } catch { /* initiator will time out */ }
        return
      }
      if (state.status !== 'idle') {
        try { await backend.signalVoice({ room_id: signal.room_id, recipient_id: signal.sender.id, recipient_device_id: signal.sender_device_id, call_id: signal.call_id, signal_id: newID('voice'), kind: 'busy', payload: { reason: 'busy' } }) } catch { /* caller will time out */ }
        return
      }
      const participants = signal.payload.participants?.length ? signal.payload.participants : [participant(signal.sender), ...(me() ? [me()!] : [])]
      Object.assign(state, { status: 'incoming', callID: signal.call_id, roomID: signal.room_id, peerID: signal.sender.id, peerDeviceID: signal.sender_device_id, peerName: participants.length > 2 ? `${signal.sender.display_name} 发起的群组语音` : signal.sender.display_name, participants, pendingPayload: signal.payload, muted: false, speakerMuted: false, startedAt: 0, quality: '接听后才会申请麦克风权限' })
      options.selectRoom(signal.room_id); callTimer = window.setTimeout(() => void rejectCall(), 30000); return
    }
    if (signal.call_id !== state.callID) return
    const peer = peers.get(signal.sender.id)
    if (signal.kind === 'accept' && signal.payload.description && peer) {
      try { await peer.pc.setRemoteDescription(signal.payload.description) } catch { removePeer(signal.sender.id) }
    } else if (signal.kind === 'reject' || signal.kind === 'busy' || signal.kind === 'hangup') {
      removePeer(signal.sender.id)
      if (!peers.size && state.status !== 'incoming') finish(signal.kind === 'busy' ? '成员正在通话中' : signal.kind === 'reject' ? '成员拒绝了语音通话' : '通话已结束', false)
    }
  }

  function finish(message: string, notifyPeers: boolean) {
    if (state.status === 'idle') return
    if (notifyPeers) for (const peer of peers.values()) void sendSignal(peer.user.id, 'hangup', { reason: 'timeout' }, peer.deviceID).catch(() => undefined)
    state.status = 'ending'; window.clearTimeout(callTimer); window.clearInterval(statsTimer)
    for (const userID of [...peers.keys()]) removePeer(userID)
    pendingMesh.clear(); localStream?.getTracks().forEach(track => track.stop()); localStream = null
    Object.assign(state, { status: 'idle', callID: '', roomID: '', peerID: '', peerDeviceID: '', peerName: '', participants: [], pendingPayload: null, muted: false, speakerMuted: false, startedAt: 0, duration: '00:00', quality: '等待媒体连接', speaking: false })
    if (message) options.notify(message)
  }

  function startStats() { window.clearInterval(statsTimer); statsTimer = window.setInterval(() => void updateStats(), 1000); void updateStats() }
  async function updateStats() {
    if (state.status !== 'connected') return
    const elapsed = Math.max(0, Math.floor((Date.now() - state.startedAt) / 1000)); state.duration = `${String(Math.floor(elapsed / 60)).padStart(2, '0')}:${String(elapsed % 60).padStart(2, '0')}`
    let latency = 0; let samples = 0; let loss = 0
    for (const peer of peers.values()) try {
      const reports = await peer.pc.getStats(); reports.forEach(report => {
        if (report.type === 'candidate-pair' && report.state === 'succeeded' && (report.selected || report.nominated) && report.currentRoundTripTime != null) { latency += report.currentRoundTripTime * 1000; samples++ }
        if (report.type === 'inbound-rtp' && report.kind === 'audio') { const total = (report.packetsReceived || 0) + (report.packetsLost || 0); if (total) loss = Math.max(loss, Math.max(0, report.packetsLost || 0) / total * 100); state.speaking ||= (report.audioLevel || 0) > 0.02 }
      })
    } catch { /* optional diagnostics */ }
    state.quality = `${peers.size} 条加密语音链路${samples ? ` · 平均延迟 ${Math.round(latency / samples)} ms` : ''}${loss ? ` · 丢包 ${loss.toFixed(1)}%` : ''}`
  }

  function toggleMute() { state.muted = !state.muted; localStream?.getAudioTracks().forEach(track => { track.enabled = !state.muted }) }
  function toggleSpeaker() { state.speakerMuted = !state.speakerMuted; for (const peer of peers.values()) peer.audio.muted = state.speakerMuted }
  async function changeMicrophone() {
    localStorage.setItem('voiceMicrophone', state.microphoneID)
    if (!localStream || !peers.size) return
    try { const stream = await acquireStream(); const track = stream.getAudioTracks()[0]; await Promise.all([...peers.values()].map(peer => peer.pc.getSenders().find(item => item.track?.kind === 'audio')?.replaceTrack(track))); localStream.getTracks().forEach(item => item.stop()); localStream = stream; track.enabled = !state.muted } catch (error) { options.notify(`切换麦克风失败：${errorMessage(error)}`) }
  }
  async function applySpeaker() {
    localStorage.setItem('voiceSpeaker', state.speakerID)
    try { await Promise.all([...peers.values()].map(peer => (peer.audio as HTMLAudioElement & { setSinkId?: (id: string) => Promise<void> }).setSinkId?.(state.speakerID))) } catch (error) { options.notify(`切换扬声器失败：${errorMessage(error)}`) }
  }
  function validateNetwork() { if (state.status !== 'idle') { const network = options.getState()?.network; if (network?.status !== 'connected' || network.room_id !== state.roomID || !network.virtual_ip) finish('虚拟局域网已断开，语音通话结束', false) } }
  function dispose() { finish('', false) }

  return { state, active, connected, incoming, statusLabel, microphones, speakers, remoteAudio, refreshDevices, startCall, startGroupCall, acceptCall, rejectCall, hangup, handleSignal, toggleMute, toggleSpeaker, changeMicrophone, applySpeaker, validateNetwork, dispose }
}

function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error) }
