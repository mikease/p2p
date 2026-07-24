import { computed, reactive, ref } from 'vue'
import { backend } from '../services/backend'
import type { BootstrapState, RoomView, UserView, VoiceSignal } from '../types'

type VoiceStatus = 'idle' | 'connecting' | 'outgoing' | 'incoming' | 'connected' | 'ending'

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
    pendingPayload: null as VoiceSignal['payload'] | null,
    microphoneID: localStorage.getItem('voiceMicrophone') || '',
    speakerID: localStorage.getItem('voiceSpeaker') || '',
  })
  const microphones = ref<MediaDeviceInfo[]>([])
  const speakers = ref<MediaDeviceInfo[]>([])
  const remoteAudio = ref<HTMLAudioElement | null>(null)
  let peerConnection: RTCPeerConnection | null = null
  let localStream: MediaStream | null = null
  let remoteStream: MediaStream | null = null
  let statsTimer = 0
  let callTimer = 0
  let disconnectTimer = 0

  const active = computed(() => state.status !== 'idle')
  const connected = computed(() => state.status === 'connected')
  const incoming = computed(() => state.status === 'incoming')
  const statusLabel = computed(() => ({
    idle: '语音空闲', connecting: '正在建立加密音频', outgoing: '等待对方接听',
    incoming: '收到语音邀请', connected: '通话中', ending: '正在结束通话',
  })[state.status])

  function newID(prefix: string) {
    return `${prefix}_${crypto.randomUUID().replaceAll('-', '')}`
  }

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
    const stream = await navigator.mediaDevices.getUserMedia({
      video: false,
      audio: {
        deviceId: state.microphoneID ? { exact: state.microphoneID } : undefined,
        channelCount: 1,
        echoCancellation: true,
        noiseSuppression: true,
        autoGainControl: true,
      },
    })
    await refreshDevices()
    return stream
  }

  function createPeer() {
    const pc = new RTCPeerConnection({ iceServers: [], bundlePolicy: 'max-bundle', rtcpMuxPolicy: 'require' })
    if (!localStream) throw new Error('麦克风尚未就绪')
    localStream.getAudioTracks().forEach(track => pc.addTrack(track, localStream!))
    pc.ontrack = event => {
      remoteStream = event.streams[0] || new MediaStream([event.track])
      if (remoteAudio.value) {
        remoteAudio.value.srcObject = remoteStream
        void remoteAudio.value.play().catch(() => undefined)
      }
    }
    pc.onconnectionstatechange = () => {
      if (pc !== peerConnection) return
      if (pc.connectionState === 'connected') {
        window.clearTimeout(callTimer)
        window.clearTimeout(disconnectTimer)
        state.status = 'connected'
        state.startedAt ||= Date.now()
        startStats()
      } else if (pc.connectionState === 'failed' || pc.connectionState === 'closed') {
        finish('语音媒体连接已断开', false)
      } else if (pc.connectionState === 'disconnected') {
        window.clearTimeout(disconnectTimer)
        disconnectTimer = window.setTimeout(() => finish('语音网络超时，通话已结束', false), 10000)
      }
    }
    return pc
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
    const seen = new Set<string>()
    let candidates = 0
    const lines: string[] = []
    for (const line of description.sdp.split(/\r?\n/)) {
      if (!line.startsWith('a=candidate:')) { lines.push(line); continue }
      const parts = line.split(/\s+/)
      const typeIndex = parts.indexOf('typ')
      if (parts.length < 8 || parts[2]?.toLowerCase() !== 'udp' || typeIndex < 0 || parts[typeIndex + 1] !== 'host') continue
      const key = `${parts[1]}:${parts[2]}:${parts[5]}`
      if (seen.has(key)) continue
      seen.add(key)
      parts[4] = virtualIP
      candidates++
      lines.push(parts.join(' '))
    }
    if (!candidates) throw new Error('系统没有提供可用于虚拟网卡的 UDP 语音端口')
    return { type: description.type, sdp: lines.join('\r\n') }
  }

  async function sendSignal(kind: VoiceSignal['kind'], payload: VoiceSignal['payload']) {
    const result = await backend.signalVoice({
      room_id: state.roomID, recipient_id: state.peerID, call_id: state.callID,
      recipient_device_id: state.peerDeviceID || undefined, signal_id: newID('voice'), kind, payload,
    })
    if (result?.recipient_device_id) state.peerDeviceID = result.recipient_device_id
    return result
  }

  async function startCall(user: UserView) {
    const room = options.getRoom()
    const app = options.getState()
    if (!room || state.status !== 'idle') return
    if (app?.network.status !== 'connected' || app.network.room_id !== room.id) {
      options.notify('请先连接当前房间，再发起语音通话')
      return
    }
    if (!window.confirm(`呼叫 ${user.display_name}？\n\n继续后系统会请求麦克风权限，音频不会发送到协调服务器。`)) return
    Object.assign(state, { status: 'connecting', callID: newID('call'), roomID: room.id, peerID: user.id, peerDeviceID: '', peerName: user.display_name, pendingPayload: null, muted: false, speakerMuted: false, startedAt: 0, quality: '正在准备麦克风' })
    const callID = state.callID
    try {
      const stream = await acquireStream()
      if (state.callID !== callID) { stream.getTracks().forEach(track => track.stop()); return }
      localStream = stream
      peerConnection = createPeer()
      await peerConnection.setLocalDescription(await peerConnection.createOffer({ offerToReceiveAudio: true }))
      await waitForIce(peerConnection)
      if (state.callID !== callID) return
      const description = virtualDescription(peerConnection.localDescription)
      state.status = 'outgoing'
      state.quality = '邀请已加密发送'
      await sendSignal('invite', { description })
      callTimer = window.setTimeout(() => finish('对方暂未接听', true), 30000)
    } catch (error) {
      finish(error instanceof DOMException && error.name === 'NotAllowedError' ? '未获得麦克风权限' : errorMessage(error), false)
    }
  }

  async function acceptCall() {
    if (state.status !== 'incoming' || !state.pendingPayload?.description) return
    state.status = 'connecting'
    const callID = state.callID
    try {
      const stream = await acquireStream()
      if (state.callID !== callID) { stream.getTracks().forEach(track => track.stop()); return }
      localStream = stream
      peerConnection = createPeer()
      await peerConnection.setRemoteDescription(state.pendingPayload.description)
      await peerConnection.setLocalDescription(await peerConnection.createAnswer())
      await waitForIce(peerConnection)
      if (state.callID !== callID) return
      const description = virtualDescription(peerConnection.localDescription)
      state.pendingPayload = null
      await sendSignal('accept', { description })
      callTimer = window.setTimeout(() => { if (state.status !== 'connected') finish('语音连接超时', true) }, 20000)
    } catch (error) {
      try { await sendSignal('reject', { reason: 'media_error' }) } catch { /* peer may be offline */ }
      finish(error instanceof DOMException && error.name === 'NotAllowedError' ? '未获得麦克风权限，已拒绝来电' : errorMessage(error), false)
    }
  }

  async function rejectCall() {
    if (state.status !== 'incoming') return
    try { await sendSignal('reject', { reason: 'declined' }) } catch { /* peer may be offline */ }
    finish('已拒绝语音通话', false)
  }

  async function hangup() {
    if (state.status === 'idle') return
    try { await sendSignal('hangup', { reason: 'user_hangup' }) } catch { /* local cleanup still wins */ }
    finish('通话已结束', false)
  }

  async function handleSignal(signal: VoiceSignal) {
    if (!signal?.call_id || !signal.sender?.id || !signal.payload) return
    if (signal.kind === 'invite') {
      const app = options.getState()
      const room = app?.snapshot?.rooms.find(item => item.id === signal.room_id)
      const member = room?.members.find(item => item.user.id === signal.sender.id)
      if (!room || !member || app?.network.status !== 'connected' || app.network.room_id !== room.id) return
      if (state.status !== 'idle') {
        try {
          await backend.signalVoice({ room_id: signal.room_id, recipient_id: signal.sender.id, recipient_device_id: signal.sender_device_id, call_id: signal.call_id, signal_id: newID('voice'), kind: 'busy', payload: { reason: 'busy' } })
        } catch { /* caller will time out */ }
        return
      }
      Object.assign(state, { status: 'incoming', callID: signal.call_id, roomID: signal.room_id, peerID: signal.sender.id, peerDeviceID: signal.sender_device_id, peerName: signal.sender.display_name, pendingPayload: signal.payload, muted: false, speakerMuted: false, startedAt: 0, quality: '接听后才会申请麦克风权限' })
      options.selectRoom(signal.room_id)
      callTimer = window.setTimeout(() => void rejectCall(), 30000)
      return
    }
    if (signal.call_id !== state.callID || signal.sender.id !== state.peerID || (state.peerDeviceID && signal.sender_device_id !== state.peerDeviceID)) return
    if (signal.kind === 'accept' && state.status === 'outgoing' && signal.payload.description && peerConnection) {
      window.clearTimeout(callTimer)
      state.status = 'connecting'
      try { await peerConnection.setRemoteDescription(signal.payload.description) }
      catch (error) { finish(`无法建立语音连接：${errorMessage(error)}`, false) }
    } else if (signal.kind === 'reject') finish('对方拒绝了语音通话', false)
    else if (signal.kind === 'busy') finish('对方正在通话中', false)
    else if (signal.kind === 'hangup') finish('对方已挂断', false)
  }

  function finish(message: string, notifyPeer: boolean) {
    if (state.status === 'idle') return
    if (notifyPeer && state.peerID && state.callID) void sendSignal('hangup', { reason: 'timeout' }).catch(() => undefined)
    const pc = peerConnection
    state.status = 'ending'
    peerConnection = null
    window.clearTimeout(callTimer)
    window.clearTimeout(disconnectTimer)
    window.clearInterval(statsTimer)
    pc?.close()
    localStream?.getTracks().forEach(track => track.stop())
    remoteStream?.getTracks().forEach(track => track.stop())
    localStream = null
    remoteStream = null
    if (remoteAudio.value) remoteAudio.value.srcObject = null
    Object.assign(state, { status: 'idle', callID: '', roomID: '', peerID: '', peerDeviceID: '', peerName: '', pendingPayload: null, muted: false, speakerMuted: false, startedAt: 0, duration: '00:00', quality: '等待媒体连接', speaking: false })
    if (message) options.notify(message)
  }

  function startStats() {
    window.clearInterval(statsTimer)
    statsTimer = window.setInterval(() => void updateStats(), 1000)
    void updateStats()
  }

  async function updateStats() {
    if (!peerConnection || state.status !== 'connected') return
    const elapsed = Math.max(0, Math.floor((Date.now() - state.startedAt) / 1000))
    state.duration = `${String(Math.floor(elapsed / 60)).padStart(2, '0')}:${String(elapsed % 60).padStart(2, '0')}`
    try {
      const reports = await peerConnection.getStats()
      let inbound: any = null
      let pair: any = null
      reports.forEach(report => {
        if (report.type === 'inbound-rtp' && report.kind === 'audio') inbound = report
        if (report.type === 'candidate-pair' && report.state === 'succeeded' && (report.selected || report.nominated)) pair = report
      })
      const parts: string[] = []
      if (pair?.currentRoundTripTime != null) parts.push(`延迟 ${Math.round(pair.currentRoundTripTime * 1000)} ms`)
      if (inbound) {
        const total = (inbound.packetsReceived || 0) + (inbound.packetsLost || 0)
        if (total) parts.push(`丢包 ${(Math.max(0, inbound.packetsLost || 0) / total * 100).toFixed(1)}%`)
        if (inbound.jitter != null) parts.push(`抖动 ${Math.round(inbound.jitter * 1000)} ms`)
        state.speaking = (inbound.audioLevel || 0) > 0.02
      }
      state.quality = parts.length ? parts.join(' · ') : '连接质量：优质'
    } catch { /* stats are optional */ }
  }

  function toggleMute() {
    state.muted = !state.muted
    localStream?.getAudioTracks().forEach(track => { track.enabled = !state.muted })
  }

  function toggleSpeaker() {
    state.speakerMuted = !state.speakerMuted
    if (remoteAudio.value) remoteAudio.value.muted = state.speakerMuted
  }

  async function changeMicrophone() {
    localStorage.setItem('voiceMicrophone', state.microphoneID)
    if (!localStream || !peerConnection) return
    try {
      const stream = await acquireStream()
      const track = stream.getAudioTracks()[0]
      const sender = peerConnection.getSenders().find(item => item.track?.kind === 'audio')
      await sender?.replaceTrack(track)
      localStream.getTracks().forEach(item => item.stop())
      localStream = stream
      track.enabled = !state.muted
    } catch (error) { options.notify(`切换麦克风失败：${errorMessage(error)}`) }
  }

  async function applySpeaker() {
    localStorage.setItem('voiceSpeaker', state.speakerID)
    const audio = remoteAudio.value as (HTMLAudioElement & { setSinkId?: (deviceID: string) => Promise<void> }) | null
    if (!audio?.setSinkId) return
    try { await audio.setSinkId(state.speakerID) }
    catch (error) { options.notify(`切换扬声器失败：${errorMessage(error)}`) }
  }

  function validateNetwork() {
    if (state.status === 'idle') return
    const network = options.getState()?.network
    if (network?.status !== 'connected' || network.room_id !== state.roomID || !network.virtual_ip) finish('虚拟局域网已断开，语音通话结束', false)
  }

  function dispose() {
    finish('', false)
  }

  return { state, active, connected, incoming, statusLabel, microphones, speakers, remoteAudio, refreshDevices, startCall, acceptCall, rejectCall, hangup, handleSignal, toggleMute, toggleSpeaker, changeMicrophone, applySpeaker, validateNetwork, dispose }
}

function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : String(error)
}
