<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { EventsOn, Quit, WindowMinimise, WindowToggleMaximise } from '../wailsjs/runtime/runtime'
import AppIcon from './components/AppIcon.vue'
import { useVoice } from './composables/useVoice'
import { backend, visualPreview } from './services/backend'
import type { BackendEvent, BootstrapState, ChatMessage, CoordinatorCheck, FileTransfer, NetworkState, Page, PreflightState, RoomMemberView, RoomView, UserView } from './types'

const nav: { page: Page; label: string; icon: string }[] = [
  { page: 'home', label: '首页', icon: 'home' },
  { page: 'friends', label: '好友', icon: 'users' },
  { page: 'chat', label: '聊天', icon: 'chat' },
  { page: 'links', label: '链接', icon: 'link' },
  { page: 'settings', label: '设置与诊断', icon: 'settings' },
]
const validPages = new Set<Page>(nav.map(item => item.page))
const legacyStoredPage = localStorage.getItem('activePage')
const storedPage = (legacyStoredPage === 'room' || legacyStoredPage === 'files' ? 'chat' : legacyStoredPage) as Page | null
const previewParams = visualPreview ? new URLSearchParams(window.location.search) : null
const previewPage = previewParams?.get('page') as Page | null
const previewSetupStep = Math.min(4, Math.max(0, Number(previewParams?.get('setup') || 0)))
const previewSetupUser = previewParams?.get('setupUser') || ''
const previewTheme = previewParams?.get('theme')

const state = ref<BootstrapState | null>(null)
const preflight = ref<PreflightState | null>(null)
const activePage = ref<Page>(previewPage && validPages.has(previewPage) ? previewPage : storedPage && validPages.has(storedPage) ? storedPage : 'home')
const selectedRoomId = ref(localStorage.getItem('selectedRoomId') || '')
const loading = ref(true)
const busy = ref(false)
const serviceError = ref('')
const toastMessage = ref('')
const toastError = ref(false)
const dark = ref(previewTheme ? previewTheme !== 'light' : localStorage.getItem('theme') !== 'light')
const setupStep = ref(previewSetupStep || 1)
const setupMode = ref<'register' | 'login'>('register')
const setupRecovery = ref(false)
const setupPassword = ref('')
const setupPasswordConfirm = ref('')
const serverCheck = ref<CoordinatorCheck | null>(null)
const checkingServer = ref(false)
const setupAccountStatus = ref<'idle' | 'checking' | 'verified' | 'failed'>('idle')
const setupAccountMessage = ref('等待验证账号')
const setupVerified = ref(false)
const setup = reactive({ coordinator_url: 'https://shuan.space', deployment_token: '', username: '', stun: '38.76.183.75:3478,stun.l.google.com:19302,global.stun.twilio.com:3478', relay: '38.76.183.75:3479,wss://shuan.space/v1/relay', tun_name: 'VirtualLAN' })
let setupHydrated = false

const showCreate = ref(false)
const showJoin = ref(false)
const showInvite = ref(false)
const showFileTransfer = ref(false)
const showVoiceDialer = ref(false)
const roomName = ref('')
const inviteCode = ref('')
const friendQuery = ref('')
const friendResults = ref<UserView[]>([])
const friendTab = ref<'all' | 'pending'>('all')
const chatText = ref('')
const chatView = ref<'rooms' | 'conversation'>('rooms')
const messages = ref<ChatMessage[]>([])
const transfers = ref<FileTransfer[]>([])
const fileRecipient = ref('')
const voiceRecipients = ref<string[]>([])
const settingsTab = ref<'account' | 'network' | 'logs'>('account')
const closeBehavior = ref<'background' | 'exit'>('background')
const appVersion = ref('')
const repairSummary = ref('')

let refreshTimer = 0
let toastTimer = 0
let unlisten: (() => void) | undefined
let refreshSequence = 0
let messageSequence = 0
let fileSequence = 0
let startupSequence = 0

const snapshot = computed(() => state.value?.snapshot)
const network = computed(() => state.value?.network)
const rooms = computed(() => snapshot.value?.rooms || [])
const selectedRoom = computed<RoomView | undefined>(() => rooms.value.find(room => room.id === selectedRoomId.value) || rooms.value[0])
const selectedMembers = computed(() => {
  const unique = new Map<string, RoomMemberView>()
  for (const member of selectedRoom.value?.members || []) if (!unique.has(member.user.id)) unique.set(member.user.id, member)
  return [...unique.values()]
})
const memberCount = (room: RoomView) => new Set(room.members.map(member => member.user.id)).size
const fileRecipients = computed(() => selectedMembers.value.filter(member => member.user.id !== snapshot.value?.me.id && member.user.online))
const selectedVoiceUsers = computed(() => fileRecipients.value.filter(member => voiceRecipients.value.includes(member.user.id)).map(member => member.user))
const pageTransitionKey = computed(() => `${activePage.value}:${activePage.value === 'chat' ? chatView.value : 'page'}`)
const onlineFriends = computed(() => (snapshot.value?.friends || []).filter(friend => friend.online))
const onlineNetworkPeers = computed(() => (network.value?.peers || []).filter(peer => peer.online && peer.path !== 'offline'))
const networkPolicyLabel = computed(() => network.value?.network_policy === 'account' ? '仅本账号设备' : network.value?.network_policy === 'all' ? '服务器全部设备' : '好友与共同房间')
const relaySummary = computed(() => {
  const ready = [network.value?.udp_relay_ready && 'UDP', network.value?.quic_relay_ready && 'QUIC', network.value?.wss_relay_ready && 'WSS'].filter(Boolean)
  return ready.length ? `${ready.join(' / ')} 可用` : '未确认'
})
const selectedRelayPath = computed(() => (network.value?.relay_paths || []).find(path => path.selected))
const iceConnectedCount = computed(() => (network.value?.ice_paths || []).filter(path => ['connected', 'completed'].includes(path.state)).length)
const portMappingLabel = computed(() => {
  const mapping = network.value?.port_mapping
  if (!mapping?.enabled) return '已关闭'
  if (mapping.external) return `${(mapping.method || '映射').toUpperCase()} · ${mapping.external}`
  if (mapping.error) return `探测失败 · ${mapping.error}`
  return mapping.supported ? `${(mapping.protocols || []).join(' / ')} · 等待映射` : '路由器未提供映射服务'
})
const updateLabel = computed(() => {
  const update = state.value?.update
  if (!update?.enabled) return update?.error || '当前构建未启用自动更新'
  if (update.error) return `检查失败 · ${update.error}`
  if (update.available && update.downloaded) return `v${update.available_version} 已验证并下载`
  if (update.available) return `发现 v${update.available_version}`
  return update.checked_at ? `当前已是最新版 · v${update.current_version}` : `当前版本 v${update.current_version}`
})
function relayQuality(path: NonNullable<NetworkState['relay_paths']>[number]) {
  if (!path.available) return '不可达'
  const loss = `${Math.max(0, path.loss * 100).toFixed(1)}%`
  return `${path.rtt_ms} ms · 抖动 ${path.jitter_ms} ms · 丢包 ${loss}`
}
function gamePortLabel(port: { protocol: string; from: number; to: number; purpose: string }) {
  const number = port.from === port.to ? `${port.from}` : `${port.from}-${port.to}`
  return `${port.protocol.toUpperCase()} ${number} · ${port.purpose}`
}
const networkConnected = computed(() => network.value?.status === 'connected')
// The adapter belongs to one account-level mesh. Rooms only decide who may
// chat, call, and exchange files; selecting a room never restarts Wintun.
const selectedRoomConnected = computed(() => networkConnected.value)
const selectedRoomPunchReady = computed(() => (network.value?.direct_peers || 0) > 0)
const selectedRoomTransportOnly = computed(() => !selectedRoomConnected.value && selectedRoomPunchReady.value && ['starting', 'error', 'transport_only'].includes(network.value?.status || ''))
const selectedNetworkStatus = computed(() => selectedRoomTransportOnly.value ? 'transport_only' : network.value?.status || 'stopped')
const directEndpointLabel = computed(() => selectedRoomPunchReady.value ? Object.values(network.value?.direct_endpoints || {}).join('、') || '已建立直连' : '—')
const currentDirectEndpointLabel = computed(() => Object.values(network.value?.direct_endpoints || {}).join('、') || '—')
const isOwner = computed(() => selectedRoom.value?.owner_id === snapshot.value?.me.id)
const inviteCandidates = computed(() => (snapshot.value?.friends || []).filter(friend => !selectedRoom.value?.members.some(member => member.user.id === friend.id)))
const activeTransfers = computed(() => transfers.value.filter(item => !['completed', 'cancelled', 'rejected'].includes(item.local?.status || item.status)))
const transferHistory = computed(() => transfers.value.filter(item => ['completed', 'cancelled', 'rejected'].includes(item.local?.status || item.status)))
const unreadMessages = computed(() => rooms.value.reduce((sum, room) => sum + (room.unread_count || 0), 0))
const pendingFiles = computed(() => transfers.value.filter(item => ['proposed', 'accepted', 'transferring', 'paused', 'failed'].includes(item.local?.status || item.status)).length)
const communicationBadge = computed(() => unreadMessages.value + pendingFiles.value)
const setupUsernameValid = computed(() => /^[a-zA-Z0-9_]{3,24}$/.test(setup.username.trim()))
const setupPasswordValid = computed(() => {
  const length = new TextEncoder().encode(setupPassword.value).length
  return length >= 8 && length <= 64 && !/[\r\n\0]/.test(setupPassword.value)
})
const setupAccountValid = computed(() => setupUsernameValid.value && setupPasswordValid.value && ((setupMode.value === 'login' && !setupRecovery.value) || setupPassword.value === setupPasswordConfirm.value))
const networkLabel = computed(() => {
  if (selectedRoomConnected.value) return `已连接 · ${network.value?.virtual_ip || '正在分配地址'}`
  if (selectedRoomTransportOnly.value) return 'P2P 打洞成功 · 虚拟网卡失败'
  if (selectedNetworkStatus.value === 'starting') return '正在建立连接'
  if (selectedNetworkStatus.value === 'error') return '连接异常'
  return '等待联机'
})
const currentNetworkLabel = computed(() => {
  if (network.value?.status === 'connected') return `已连接 · ${network.value.virtual_ip || '正在分配地址'}`
  if (network.value?.status === 'transport_only') return 'P2P 打洞成功 · 虚拟网卡失败'
  if (network.value?.status === 'starting') return '正在建立连接'
  if (network.value?.status === 'stopping') return '正在断开连接'
  if (network.value?.status === 'repairing') return '正在修复虚拟网卡'
  if (network.value?.status === 'error') return '连接异常'
  return '等待联机'
})
const networkErrorHint = computed(() => {
  const raw = network.value?.last_error?.trim() || ''
  if (!raw) return selectedRoomTransportOnly.value || network.value?.status === 'transport_only' ? 'Wintun 虚拟网卡尚未就绪，请打开诊断日志查看原因' : ''
  const marker = 'start virtual adapter:'
  const markerIndex = raw.indexOf(marker)
  return markerIndex >= 0 ? raw.slice(markerIndex + marker.length).trim() : raw
})
const greeting = computed(() => {
  const hour = new Date().getHours()
  return `${hour < 6 ? '夜深了' : hour < 12 ? '上午好' : hour < 18 ? '下午好' : '晚上好'}，${snapshot.value?.me.display_name || '玩家'}`
})

function notify(message: string, error = false) {
  toastMessage.value = message.replace(/^Error:\s*/, '')
  toastError.value = error
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => { toastMessage.value = ''; toastError.value = false }, 3400)
}

const voice = useVoice({
  getState: () => state.value,
  getRoom: () => selectedRoom.value,
  selectRoom: id => chooseRoom(id),
  notify: message => notify(message),
})

function choosePage(page: Page) {
  activePage.value = page
  localStorage.setItem('activePage', page)
  if (page === 'chat') chatView.value = 'rooms'
}

function openChatRoom(id: string) {
  chooseRoom(id)
  activePage.value = 'chat'
  localStorage.setItem('activePage', 'chat')
  chatView.value = 'conversation'
}

function chooseRoom(id: string) {
  if (!id) return
  selectedRoomId.value = id
  localStorage.setItem('selectedRoomId', id)
  fileRecipient.value = ''
  void loadMessages()
  void loadFiles()
}

async function refresh(silent = true) {
  if (setupVerified.value && state.value?.setup_required) return
  const request = ++refreshSequence
  try {
    const nextState = await backend.bootstrap()
    if (request !== refreshSequence) return
    if (previewSetupStep) {
      nextState.setup_required = true
      nextState.config.username = previewSetupUser
    }
    state.value = nextState
    if (state.value.setup_required && !setupHydrated) {
      setup.coordinator_url = state.value.config.coordinator_url
      setup.stun = state.value.config.stun
      setup.relay = state.value.config.relay
      setup.tun_name = state.value.config.tun_name || 'VirtualLAN'
      setup.username = state.value.config.username || ''
      setupMode.value = state.value.config.username ? 'login' : 'register'
      setupHydrated = true
    }
    serviceError.value = state.value.error || ''
    if (!selectedRoomId.value || !rooms.value.some(room => room.id === selectedRoomId.value)) {
      selectedRoomId.value = rooms.value[0]?.id || ''
      if (selectedRoomId.value) localStorage.setItem('selectedRoomId', selectedRoomId.value)
      else localStorage.removeItem('selectedRoomId')
    }
    voice.validateNetwork()
  } catch (error) {
    if (request === refreshSequence) {
      serviceError.value = errorText(error)
      if (!silent) notify(serviceError.value, true)
    }
  }
}

function wait(delay: number) { return new Promise(resolve => window.setTimeout(resolve, delay)) }

async function initialise() {
  const request = ++startupSequence
  const startedAt = performance.now()
  loading.value = true
  serviceError.value = ''
  try {
    const deadline = Date.now() + 18000
    let ready = false
    while (request === startupSequence && Date.now() < deadline) {
      const status = await backend.status()
      appVersion.value = status.version || ''
      if (status.close_behavior === 'background' || status.close_behavior === 'exit') closeBehavior.value = status.close_behavior
      if (status.ready) {
        ready = true
        break
      }
      if (status.error) throw new Error(status.error)
      await wait(150)
    }
    if (!ready) throw new Error('联机核心启动超时，请重新启动程序或检查安全软件拦截')
    await refresh(true)
    if (!state.value) throw new Error(serviceError.value || '无法读取联机大厅状态')
    preflight.value = await backend.preflight()
    if (activePage.value === 'chat') { await loadMessages(); await loadFiles() }
  } catch (error) {
    if (request === startupSequence) serviceError.value = errorText(error)
  } finally {
    const remaining = visualPreview ? 0 : 850 - (performance.now() - startedAt)
    if (remaining > 0) await wait(remaining)
    if (request === startupSequence) loading.value = false
  }
}

async function updateCloseBehavior(behavior: 'background' | 'exit') {
  const previous = closeBehavior.value
  closeBehavior.value = behavior
  try {
    await backend.setCloseBehavior(behavior)
    notify(behavior === 'background' ? '关闭窗口后将在系统托盘继续运行' : '关闭窗口后将断开网络并退出程序')
  } catch (error) {
    closeBehavior.value = previous
    notify(errorText(error), true)
  }
}

function closeWindow() { Quit() }

async function connectRoomAutomatically(roomID: string) {
  if (state.value?.network.status === 'stopped' || !state.value?.network.status) await backend.connect(roomID)
}

function openFileTransfer(userID = '') {
  fileRecipient.value = userID
  showFileTransfer.value = true
  void loadFiles()
}

function openVoiceDialer(userID = '') {
  voiceRecipients.value = userID ? [userID] : []
  showVoiceDialer.value = true
}

function toggleVoiceRecipient(userID: string) {
  voiceRecipients.value = voiceRecipients.value.includes(userID) ? voiceRecipients.value.filter(id => id !== userID) : [...voiceRecipients.value, userID]
}

async function callSelectedMembers() {
  if (!selectedVoiceUsers.value.length) return
  showVoiceDialer.value = false
  await voice.startGroupCall(selectedVoiceUsers.value)
}

async function createRoom() {
  if (!roomName.value.trim()) return
  busy.value = true
  try {
    const room = await backend.createRoom(roomName.value.trim())
    selectedRoomId.value = room.id
    showCreate.value = false
    roomName.value = ''
    activePage.value = 'chat'
    chatView.value = 'rooms'
    await refresh()
    await connectRoomAutomatically(room.id)
    await refresh()
    notify('房间创建成功，全局虚拟网络保持连接')
  } catch (error) { notify(errorText(error), true) } finally { busy.value = false }
}

async function joinRoom() {
  if (!inviteCode.value.trim()) return
  busy.value = true
  try {
    const room = await backend.joinRoom(inviteCode.value.trim().toUpperCase())
    selectedRoomId.value = room.id
    showJoin.value = false
    inviteCode.value = ''
    activePage.value = 'chat'
    chatView.value = 'rooms'
    await refresh()
    await connectRoomAutomatically(room.id)
    await refresh()
    notify('已加入房间，全局虚拟网络保持连接')
  } catch (error) { notify(errorText(error), true) } finally { busy.value = false }
}

async function searchFriends() {
  if (!friendQuery.value.trim()) { friendResults.value = []; return }
  try {
    const result = await backend.searchFriends(friendQuery.value.trim())
    const unavailable = new Set([
      ...(snapshot.value?.friends || []).map(user => user.id),
      ...(snapshot.value?.incoming || []).map(request => request.user.id),
      ...(snapshot.value?.outgoing || []).map(request => request.user.id),
    ])
    friendResults.value = (result.users || []).filter((user: UserView) => user.id !== snapshot.value?.me.id && !unavailable.has(user.id))
  } catch (error) { notify(errorText(error), true) }
}

async function requestFriend(username: string) {
  busy.value = true
  try {
    await backend.requestFriend(username)
    friendResults.value = friendResults.value.filter(user => user.username !== username)
    await refresh()
    notify('好友申请已发送')
  } catch (error) { notify(errorText(error), true) } finally { busy.value = false }
}

async function acceptFriend(id: string) {
  try { await backend.acceptFriend(id); await refresh(); notify('已添加好友') }
  catch (error) { notify(errorText(error), true) }
}

async function removeFriend(friend: UserView) {
  if (!window.confirm(`确定删除好友“${friend.display_name}”吗？\n\n你们共同加入的房间不会被自动退出。`)) return
  try { await backend.removeFriend(friend.id); await refresh(); notify('好友已删除') }
  catch (error) { notify(errorText(error), true) }
}

async function removeFriendRequest(id: string, incoming: boolean) {
  const action = incoming ? '拒绝' : '取消'
  if (!window.confirm(`确定${action}这条好友申请吗？`)) return
  try { await backend.removeFriendRequest(id); await refresh(); notify(incoming ? '已拒绝好友申请' : '已取消好友申请') }
  catch (error) { notify(errorText(error), true) }
}

async function inviteFriend(userId: string) {
  if (!selectedRoom.value) return
  try {
    await backend.inviteFriend(selectedRoom.value.id, userId)
    showInvite.value = false
    await refresh()
    notify('好友已加入房间')
  } catch (error) { notify(errorText(error), true) }
}

async function removeMember(userId: string) {
  if (!selectedRoom.value || !window.confirm('确定将这位成员移出房间？其当前联机权限会立即失效。')) return
  try { await backend.removeMember(selectedRoom.value.id, userId); await refresh(); notify('成员已移出房间') }
  catch (error) { notify(errorText(error), true) }
}

async function leaveRoom() {
  if (!selectedRoom.value) return
  const deleting = isOwner.value
  const prompt = deleting
    ? `确定删除房间“${selectedRoom.value.name}”吗？\n\n所有成员会失去房间访问权限，历史消息也无法再从服务器读取。`
    : `确定退出房间“${selectedRoom.value.name}”吗？\n\n退出后需要新的邀请码才能再次加入。`
  if (!window.confirm(prompt)) return
  busy.value = true
  try {
    const roomID = selectedRoom.value.id
    if (voice.active.value) await voice.hangup()
    await backend.leaveRoom(roomID)
    selectedRoomId.value = ''
    localStorage.removeItem('selectedRoomId')
    messages.value = []
    await refresh(false)
    notify(deleting ? '房间已删除' : '已退出房间')
  } catch (error) { notify(errorText(error), true) } finally { busy.value = false }
}

async function toggleTunnel() {
  busy.value = true
  try {
    if (network.value?.status && network.value.status !== 'stopped') {
      if (voice.active.value) await voice.hangup()
      await backend.disconnect()
    } else {
      await backend.connect(selectedRoom.value?.id || '')
    }
    await refresh(false)
  } catch (error) { notify(errorText(error), true) } finally { busy.value = false }
}

async function repairVirtualAdapter() {
  if (!window.confirm('修复会暂时断开当前网络，检查 Wintun 驱动和数据环，清理 VirtualLAN 的旧 IP/路由后自动重新连接。\n\n不会删除其他软件的虚拟网卡，是否继续？')) return
  busy.value = true
  repairSummary.value = '正在停止网络并检查虚拟网卡…'
  try {
    if (voice.active.value) await voice.hangup()
    const result = await backend.repairTunnel()
    repairSummary.value = `修复完成 · Wintun ${result.driver_version} · 接口 ${result.interface_index}${result.removed_ipv4 ? ` · 已清理 ${result.removed_ipv4} 个旧 IP` : ''}`
    await refresh(false)
    notify(result.restarted ? '虚拟网卡修复完成，正在恢复网络' : '虚拟网卡修复完成')
  } catch (error) {
    repairSummary.value = errorText(error)
    notify(repairSummary.value, true)
    await refresh(false)
  } finally { busy.value = false }
}

async function repairFirewallRules() {
  if (!window.confirm('将只重建 Virtual LAN 自有的 client.exe UDP 入站规则，不会关闭防火墙或删除其他软件规则。是否继续？')) return
  busy.value = true
  try {
    const report = await backend.repairFirewall()
    await refresh(false)
    notify(report.rule_present ? 'Windows 防火墙规则已修复' : '防火墙修复后仍未通过检查', !report.rule_present)
  } catch (error) {
    notify(errorText(error), true)
  } finally { busy.value = false }
}

async function handleUpdate() {
  busy.value = true
  try {
    const current = state.value?.update
    if (current?.available && current.downloaded) {
      await backend.installUpdate()
      notify('已启动签名安装包，应用即将退出')
      window.setTimeout(() => backend.exit(), 300)
      return
    }
    const update = await backend.checkUpdate()
    await refresh(false)
    notify(update.available ? `v${update.available_version} 已完成签名验证和下载` : '当前已是最新版')
  } catch (error) {
    notify(errorText(error), true)
    await refresh(false)
  } finally { busy.value = false }
}

async function loadMessages() {
  if (!selectedRoom.value) { messages.value = []; return }
  const roomID = selectedRoom.value.id
  const request = ++messageSequence
  try {
    const history = await backend.messages(roomID)
    if (request !== messageSequence || selectedRoom.value?.id !== roomID) return
    const remote = history.messages || []
    const local = messages.value.filter(message => message.room_id === roomID && (message.pending || message.failed) && !remote.some(item => item.client_id === message.client_id))
    messages.value = [...remote, ...local]
    if (history.latest_sequence) await backend.markRead(roomID, history.latest_sequence)
  } catch (error) { serviceError.value = errorText(error) }
}

async function sendChat() {
  const text = chatText.value.trim()
  if (!selectedRoom.value || !text) return
  chatText.value = ''
  await sendChatText(text, crypto.randomUUID())
}

async function sendChatText(text: string, clientID: string) {
  if (!selectedRoom.value || !snapshot.value?.me) return
  const roomID = selectedRoom.value.id
  const optimistic: ChatMessage = {
    id: `pending-${clientID}`, room_id: roomID, sender: snapshot.value.me, client_id: clientID,
    text, sequence: (messages.value[messages.value.length - 1]?.sequence || 0) + 1, created_at: new Date().toISOString(), pending: true,
  }
  const existing = messages.value.findIndex(message => message.client_id === clientID)
  if (existing >= 0) messages.value.splice(existing, 1, optimistic)
  else messages.value.push(optimistic)
  try {
    await backend.sendMessage(roomID, text, clientID)
    if (selectedRoom.value?.id === roomID) await loadMessages()
  } catch (error) {
    const failed = messages.value.find(message => message.client_id === clientID)
    if (failed) { failed.pending = false; failed.failed = true }
    notify(`消息发送失败：${errorText(error)}`, true)
  }
}

async function retryMessage(message: ChatMessage) {
  if (!message.failed) return
  await sendChatText(message.text, message.client_id)
}

async function loadFiles() {
  if (!selectedRoom.value) { transfers.value = []; return }
  const roomID = selectedRoom.value.id
  const request = ++fileSequence
  try {
    const result = await backend.listFiles(roomID)
    if (request !== fileSequence || selectedRoom.value?.id !== roomID) return
    transfers.value = result.transfers || []
  }
  catch (error) { serviceError.value = errorText(error) }
}

async function sendFile() {
  if (!selectedRoom.value || !fileRecipient.value || !selectedRoomConnected.value) return
  const roomID = selectedRoom.value.id
  const recipientID = fileRecipient.value
  try {
    const picked = await backend.pickFile()
    if (picked.cancelled) return
    if (!window.confirm(`发送“${picked.file_name}”（${formatBytes(picked.size)}）？\n\n对方在线时会自动接收到“下载\\Virtual LAN”。`)) return
    await backend.proposeFile(roomID, recipientID, picked.selection_id)
    await loadFiles()
    notify('文件已开始发送')
  } catch (error) { notify(errorText(error), true) }
}

async function fileAction(action: string, id: string) {
  try { await backend.fileAction(action, id); await loadFiles() }
  catch (error) { notify(errorText(error), true) }
}

async function completeSetup() {
  busy.value = true
  serviceError.value = ''
  try {
    if (!setupVerified.value) {
      setupStep.value = 3
      throw new Error('请先验证账号和联机环境')
    }
    setupVerified.value = false
    setupPassword.value = ''
    setupPasswordConfirm.value = ''
    await refresh(false)
    if (state.value?.setup_required) throw new Error(serviceError.value || '账号会话尚未生效，请重新验证')
    notify(setupMode.value === 'register' ? '账号创建成功，欢迎进入联机大厅' : '登录成功，欢迎回来')
  } catch (error) {
    if (state.value?.setup_required) setupVerified.value = true
    serviceError.value = friendlySetupError(error)
    notify(serviceError.value, true)
  } finally { busy.value = false }
}

async function advanceSetup() {
  if (setupStep.value === 2 && !setupAccountValid.value) {
    notify(!setupUsernameValid.value ? '用户名只能包含 3–24 位英文字母、数字或下划线' : !setupPasswordValid.value ? '密码必须为 8–64 个字符且不能包含换行' : '两次输入的密码不一致', true)
    return
  }
  if (setupStep.value === 2) {
    if (setupRecovery.value) {
      checkingServer.value = true
      serviceError.value = ''
      try {
        setup.username = setup.username.trim().toLowerCase()
        await backend.resetPassword(setup.username, setupPassword.value)
        setupRecovery.value = false
        setupMode.value = 'login'
        setupPasswordConfirm.value = ''
        preflight.value = null
        setupAccountStatus.value = 'idle'
        setupAccountMessage.value = '新密码已保存，等待登录验证'
        setupVerified.value = false
        setupStep.value = 3
        notify('密码已重置，旧登录和联机票据已失效')
      } catch (error) {
        serviceError.value = friendlySetupError(error)
        notify(serviceError.value, true)
      } finally { checkingServer.value = false }
      return
    }
    preflight.value = null
    setupAccountStatus.value = 'idle'
    setupAccountMessage.value = '等待验证账号'
    setupVerified.value = false
    setupStep.value = 3
    return
  }
  if (setupStep.value !== 1 && setupStep.value !== 3) { setupStep.value++; return }
  checkingServer.value = true
  serviceError.value = ''
  try {
    serverCheck.value = await backend.checkCoordinator(setup.coordinator_url.trim())
    if (!serverCheck.value.reachable) {
      serviceError.value = serverCheck.value.message
      notify(serverCheck.value.message, true)
      return
    }
    if (setupStep.value === 3) {
      preflight.value = await backend.preflight()
      if (!preflight.value.runtime_ready) throw new Error(preflight.value.message || '联机核心或 Wintun 尚未就绪')
      if (!preflight.value.administrator) throw new Error('需要管理员权限才能创建虚拟网卡，请以管理员身份重新启动程序')
      setupAccountStatus.value = 'checking'
      setupAccountMessage.value = setupMode.value === 'register' ? '正在创建并验证账号…' : '正在验证用户名和密码…'
      setup.username = setup.username.trim().toLowerCase()
      await backend.setup({ ...setup, display_name: setup.username, mode: setupMode.value, password: setupPassword.value })
      setupAccountStatus.value = 'verified'
      setupAccountMessage.value = setupMode.value === 'register' ? '账号创建并验证成功' : '用户名和密码验证成功'
      setupVerified.value = true
      notify('账号和联机环境均已验证')
    }
    setupStep.value++
  } catch (error) {
    serviceError.value = friendlySetupError(error)
    if (setupAccountStatus.value === 'checking') {
      setupAccountStatus.value = 'failed'
      setupAccountMessage.value = serviceError.value
    }
    notify(serviceError.value, true)
  } finally { checkingServer.value = false }
}

function previousSetupStep() {
  if (setupStep.value <= 1 || setupStep.value >= 4) return
  if (setupStep.value === 2 && setupRecovery.value) {
    setupRecovery.value = false
    setupPassword.value = ''
    setupPasswordConfirm.value = ''
    serviceError.value = ''
    return
  }
  setupStep.value--
  if (setupStep.value <= 2) {
    preflight.value = null
    setupAccountStatus.value = 'idle'
    setupAccountMessage.value = '等待验证账号'
    setupVerified.value = false
    serviceError.value = ''
  }
}

async function reconfigure() {
  if (!window.confirm('重新配置会退出当前账号并断开虚拟网络，是否继续？')) return
  try {
    if (voice.active.value) await voice.hangup()
    await backend.logout()
    setupStep.value = 1
    setupRecovery.value = false
    setupPassword.value = ''
    setupPasswordConfirm.value = ''
    setupAccountStatus.value = 'idle'
    setupAccountMessage.value = '等待验证账号'
    setupVerified.value = false
    setupHydrated = false
    await refresh(false)
  } catch (error) { notify(errorText(error), true) }
}

async function removeAccountDevice(deviceID: string) {
  if (!window.confirm('移除这台设备？该设备的登录会话和全局网络票据将立即失效。')) return
  busy.value = true
  try {
    await backend.removeDevice(deviceID)
    await refresh(false)
    notify('设备已移除')
  } catch (error) { notify(errorText(error), true) } finally { busy.value = false }
}

async function refreshPreflight() {
  try { preflight.value = await backend.preflight(); notify('系统检查已更新') }
  catch (error) { notify(errorText(error), true) }
}

function toggleTheme() {
  dark.value = !dark.value
  localStorage.setItem('theme', dark.value ? 'dark' : 'light')
}

function bindRemoteAudio(element: unknown) {
  voice.remoteAudio.value = element instanceof HTMLAudioElement ? element : null
  if (voice.remoteAudio.value) voice.remoteAudio.value.muted = voice.state.speakerMuted
}

function copyInvite() {
  if (selectedRoom.value) void navigator.clipboard.writeText(selectedRoom.value.invite_code).then(() => notify('邀请码已复制')).catch(error => notify(`复制失败：${errorText(error)}`, true))
}

function closeOverlays() {
  if (showFileTransfer.value) showFileTransfer.value = false
  else if (showVoiceDialer.value) showVoiceDialer.value = false
  else if (showInvite.value) showInvite.value = false
  else if (showJoin.value) showJoin.value = false
  else if (showCreate.value) showCreate.value = false
}

function handleGlobalKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape') closeOverlays()
}

function memberPath(member: RoomMemberView) {
  if (member.user.id === snapshot.value?.me.id) {
    if (selectedRoomConnected.value) return { label: '本机已连接', tone: 'direct', ip: network.value?.virtual_ip || '正在分配' }
    if (selectedRoomTransportOnly.value) return { label: '虚拟网卡异常', tone: 'transport_only', ip: '虚拟 IP 不可用' }
    return { label: '本机', tone: 'idle', ip: '等待连接' }
  }
  if (!member.user.online) return { label: '离线', tone: 'idle', ip: '—' }
  if (selectedRoomTransportOnly.value) return { label: 'P2P 已打洞', tone: 'transport_only', ip: '虚拟网卡未启动' }
  if (!selectedRoomConnected.value) return { label: '等待连接', tone: 'idle', ip: '连接后显示' }
  const deviceIDs = new Set((selectedRoom.value?.members || []).filter(item => item.user.id === member.user.id).map(item => item.device_id))
  const candidates = (network.value?.peers || []).filter(item => deviceIDs.has(item.node_id))
  const peer = candidates.find(item => item.path === 'p2p') || candidates.find(item => item.path === 'udp_relay') || candidates.find(item => item.path === 'quic_relay') || candidates.find(item => item.path === 'wss_relay') || candidates[0]
  if (!peer) return { label: '正在建立路径', tone: 'idle', ip: '分配中' }
  return { label: peerPathLabel(peer.path), tone: peer.path, ip: peer.virtual_ip || '—' }
}

function startPasswordRecovery() {
  setupRecovery.value = true
  setupPassword.value = ''
  setupPasswordConfirm.value = ''
  serviceError.value = ''
  setupAccountStatus.value = 'idle'
  setupAccountMessage.value = '等待重置密码'
}

function memberEndpoint(member: RoomMemberView) {
  if (member.user.id === snapshot.value?.me.id) return selectedRoomConnected.value ? `本机虚拟网卡 · ${network.value?.virtual_ip || '正在分配'}` : '本机网络尚未连接'
  const deviceIDs = new Set((selectedRoom.value?.members || []).filter(item => item.user.id === member.user.id).map(item => item.device_id))
  for (const deviceID of deviceIDs) {
    const endpoint = network.value?.direct_endpoints?.[deviceID]
    if (endpoint) return endpoint
  }
  const peer = (network.value?.peers || []).find(item => deviceIDs.has(item.node_id))
  if (peer?.path === 'udp_relay') return '经 UDP 加密中继转发'
  if (peer?.path === 'quic_relay') return '经 QUIC 加密中继转发'
  if (peer?.path === 'wss_relay') return '经 WSS 443 加密中继转发'
  if (peer?.path === 'offline') return '设备离线'
  return member.user.online ? '正在协商连接端点' : '设备离线'
}

function memberDeviceCount(member: RoomMemberView) {
  return new Set((selectedRoom.value?.members || []).filter(item => item.user.id === member.user.id).map(item => item.device_id)).size
}

function peerPathLabel(path: string) {
  return path === 'p2p' ? 'P2P 直连' : path === 'udp_relay' ? 'UDP 中继' : path === 'quic_relay' ? 'QUIC 中继' : path === 'wss_relay' ? 'WSS 中继' : '离线'
}

function peerEndpoint(nodeID: string, path: string) {
  if (network.value?.direct_endpoints?.[nodeID]) return network.value.direct_endpoints[nodeID]
  return path === 'udp_relay' ? '经 UDP 中继服务器转发' : path === 'quic_relay' ? '经 QUIC 中继服务器转发' : path === 'wss_relay' ? '经 WSS 443 中继服务器转发' : path === 'offline' ? '设备当前离线' : '正在协商连接端点'
}

function transferPerson(item: FileTransfer) {
  const otherID = item.sender_id === snapshot.value?.me.id ? item.recipient_id : item.sender_id
  return selectedRoom.value?.members.find(member => member.user.id === otherID)?.user.display_name || '房间成员'
}

function transferStatus(item: FileTransfer) {
  const status = item.local?.status || item.status
  return ({ proposed: '等待对方自动接收', accepted: '准备传输', transferring: '正在传输', paused: '已暂停', failed: '传输失败', completed: '已完成', cancelled: '已取消', rejected: '已拒绝' } as Record<string, string>)[status] || status
}

function formatPath(path?: string) {
  return path === 'p2p' || path === 'direct' ? 'P2P 直连' : path === 'udp_relay' ? 'UDP 中继' : path === 'quic_relay' ? 'QUIC 中继' : path === 'wss_relay' || path === 'relay' ? 'WSS 中继' : path === 'offline' ? '对方离线' : '等待路径'
}

function initials(name = '') { return [...name.trim()].slice(0, 1).join('').toUpperCase() || 'V' }
function formatTime(value: string) { return new Date(value).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' }) }
function formatBytes(value = 0) { if (!value) return '0 B'; const units = ['B', 'KB', 'MB', 'GB']; const index = Math.min(Math.floor(Math.log(value) / Math.log(1024)), 3); return `${(value / 1024 ** index).toFixed(index ? 1 : 0)} ${units[index]}` }
function fileProgress(item: FileTransfer) { return item.size ? Math.min(100, Math.round(((item.local?.transferred_bytes || 0) / item.size) * 100)) : 0 }
function errorText(error: unknown) { return error instanceof Error ? error.message.replace(/^Error:\s*/, '') : String(error).replace(/^Error:\s*/, '') }
function friendlySetupError(error: unknown) {
  const message = errorText(error)
  if (/actively refused|connectex|无法连接协调服务器/i.test(message)) return '暂时无法连接联机服务，请检查网络后重试。'
  if (/401 Unauthorized|unauthorized/i.test(message)) return '账号或密码不正确，请返回账号步骤重新输入。'
  if (/username is already taken/i.test(message)) return '这个用户名已经注册，请切换到“登录账号”。'
  if (/device is already registered/i.test(message)) return '这台设备已经绑定过账号，请切换到“登录账号”并使用原用户名。'
  if (/rate limit|429/i.test(message)) return '操作过于频繁，请稍等片刻再试。'
  return message
}

watch(fileRecipients, recipients => {
  if (!recipients.some(member => member.user.id === fileRecipient.value)) fileRecipient.value = recipients[0]?.user.id || ''
}, { immediate: true })
watch(() => setup.coordinator_url, () => { serverCheck.value = null; serviceError.value = ''; setupVerified.value = false })
watch(setupMode, () => {
  setupRecovery.value = false
  setupPasswordConfirm.value = ''
  setupAccountStatus.value = 'idle'
  setupAccountMessage.value = '等待验证账号'
  setupVerified.value = false
  serviceError.value = ''
})
watch([() => setup.username, setupPassword], () => {
  if (setupStep.value <= 2) {
    setupAccountStatus.value = 'idle'
    setupAccountMessage.value = '等待验证账号'
    setupVerified.value = false
    serviceError.value = ''
  }
})
watch(dark, value => document.documentElement.dataset.theme = value ? 'dark' : 'light', { immediate: true })

onMounted(async () => {
  window.addEventListener('keydown', handleGlobalKeydown)
  await initialise()
  refreshTimer = window.setInterval(() => {
    if (!state.value) return
    void refresh()
    if (activePage.value === 'chat') { void loadMessages(); void loadFiles() }
  }, 2200)
  if (!visualPreview) unlisten = EventsOn('backend:event', (raw: string | BackendEvent) => {
    try {
      const event = typeof raw === 'string' ? JSON.parse(raw) as BackendEvent : raw
      if (event.type === 'voice_signal' && event.voice) void voice.handleSignal(event.voice)
    } catch { /* refresh below still reconciles durable state */ }
    void refresh()
    if (activePage.value === 'chat') { void loadMessages(); void loadFiles() }
  })
})

onBeforeUnmount(() => {
  startupSequence++
  window.removeEventListener('keydown', handleGlobalKeydown)
  window.clearInterval(refreshTimer)
  window.clearTimeout(toastTimer)
  unlisten?.()
  voice.dispose()
})
</script>

<template>
  <div class="app-shell">
    <header class="titlebar">
      <div class="titlebar-drag"><span class="brand-glyph"><AppIcon name="activity" :size="17" /></span><strong>Virtual LAN</strong><small>安全联机大厅</small></div>
      <div class="window-actions">
        <button title="切换主题" @click="toggleTheme"><AppIcon :name="dark ? 'moon' : 'sun'" :size="17" /></button>
        <button title="最小化" @click="WindowMinimise"><span class="minimise-line"></span></button>
        <button title="最大化" @click="WindowToggleMaximise"><span class="maximise-box"></span></button>
        <button class="close" :title="closeBehavior === 'background' ? '隐藏到系统托盘' : '断开网络并退出程序'" @click="closeWindow">×</button>
      </div>
    </header>

    <div v-if="loading" class="loading-screen"><span class="loader"></span><strong>正在启动联机核心</strong><small>准备房间、好友与安全网络…</small></div>

    <main v-else-if="!state" class="startup-error-screen"><section class="panel"><span><AppIcon name="alert" :size="28" /></span><h1>联机核心未能启动</h1><p>{{ serviceError || '本地服务暂时没有响应' }}</p><button class="button primary" @click="initialise">重新检测</button></section></main>

    <main v-else-if="state.setup_required" class="setup-screen">
      <div class="setup-progress"><span>第 {{ setupStep }} 步 / 共 4 步</span><strong>{{ ['欢迎使用', setupRecovery ? '重置密码' : setupMode === 'register' ? '注册账号' : '登录账号', '账号与环境验证', '进入大厅'][setupStep - 1] }}</strong><div><i v-for="step in 4" :key="step" :class="{ active: step <= setupStep }"></i></div></div>
      <section class="setup-card">
        <Transition name="setup-step" mode="out-in">
        <div v-if="setupStep === 1" key="welcome" class="setup-content">
          <span class="setup-icon"><AppIcon name="wifi" :size="28" /></span><h1>欢迎使用 Virtual LAN</h1><p>创建账号后，即可和好友组建安全的虚拟局域网。</p>
          <div class="welcome-features"><article><AppIcon name="users" :size="21" /><span><strong>好友与房间</strong><small>创建房间、邀请好友，一键开始联机</small></span></article><article><AppIcon name="lock" :size="21" /><span><strong>安全连接</strong><small>聊天、文件与联机流量均经过加密保护</small></span></article></div>
          <p v-if="serverCheck" class="server-check" :class="{ ok: serverCheck.reachable }">{{ serverCheck.message }}</p>
        </div>
        <div v-else-if="setupStep === 2" key="account" class="setup-content identity-step">
          <span class="setup-icon"><AppIcon :name="setupRecovery ? 'shield' : 'users'" :size="28" /></span><h1>{{ setupRecovery ? '重置账号密码' : setupMode === 'register' ? '创建玩家账号' : '登录玩家账号' }}</h1><p>{{ setupRecovery ? '使用这台电脑保存的绑定身份验证账号并设置新密码。' : setupMode === 'register' ? '账号名称同时是好友看到的昵称。' : '使用已注册的用户名和密码继续。' }}</p>
          <div v-if="!setupRecovery" class="auth-mode" role="tablist" aria-label="账号操作"><button :class="{ active: setupMode === 'register' }" role="tab" :aria-selected="setupMode === 'register'" @click="setupMode = 'register'">注册账号</button><button :class="{ active: setupMode === 'login' }" role="tab" :aria-selected="setupMode === 'login'" @click="setupMode = 'login'">登录账号</button></div>
          <div v-else class="recovery-note"><AppIcon name="shield" :size="17" /><span><strong>仅限已绑定电脑</strong><small>重置后会让全部旧登录和全局网络票据失效。若重装系统或删除了本机身份数据，需要管理员协助恢复。</small></span></div>
          <label>用户名<input v-model="setup.username" maxlength="24" pattern="[A-Za-z0-9_]{3,24}" autocomplete="username" autocapitalize="none" spellcheck="false" placeholder="输入账号名称"></label><small class="field-help" :class="{ invalid: setup.username.length > 0 && !setupUsernameValid }">3–24 位英文字母、数字或下划线，保存后统一转为小写</small>
          <label>{{ setupRecovery ? '新密码' : '密码' }}<input v-model="setupPassword" type="password" maxlength="64" :autocomplete="setupMode === 'register' || setupRecovery ? 'new-password' : 'current-password'" placeholder="输入 8–64 位密码"></label><small class="field-help" :class="{ invalid: setupPassword.length > 0 && !setupPasswordValid }">密码长度为 8–64 个字符，请妥善保管</small>
          <template v-if="setupMode === 'register' || setupRecovery"><label>确认密码<input v-model="setupPasswordConfirm" type="password" maxlength="64" autocomplete="new-password" placeholder="再次输入密码" @keyup.enter="advanceSetup"></label><small class="field-help" :class="{ invalid: setupPasswordConfirm.length > 0 && setupPasswordConfirm !== setupPassword }">{{ setupPasswordConfirm && setupPasswordConfirm !== setupPassword ? '两次输入的密码不一致' : '再次输入密码以避免输错' }}</small></template>
          <button v-if="setupMode === 'login' && !setupRecovery" class="password-recovery-link" type="button" @click="startPasswordRecovery">忘记密码？</button>
          <p v-if="serviceError" class="setup-error">{{ serviceError }}</p>
        </div>
        <div v-else-if="setupStep === 3" key="verification" class="setup-content">
          <span class="setup-icon"><AppIcon name="shield" :size="28" /></span><h1>验证账号与联机环境</h1><p>同时验证账号密码、联机服务、虚拟网卡组件和管理员权限。</p>
          <div class="setup-checks"><article><i :class="{ ok: serverCheck?.reachable }"></i><span><strong>协调服务</strong><small>{{ serverCheck?.reachable ? '协调服务器连接正常' : '等待检测服务连接' }}</small></span></article><article><i :class="{ ok: preflight?.runtime_ready }"></i><span><strong>Go 联机核心与 Wintun</strong><small>{{ preflight?.message || '点击下方按钮开始检测' }}</small></span></article><article><i :class="{ ok: preflight?.administrator }"></i><span><strong>管理员权限</strong><small>{{ preflight?.administrator ? '权限已就绪，应用可直接管理虚拟网卡' : preflight ? '请重新启动并同意 Windows 权限确认' : '等待检测' }}</small></span></article><article><i :class="{ ok: setupAccountStatus === 'verified', failed: setupAccountStatus === 'failed', checking: setupAccountStatus === 'checking' }"></i><span><strong>玩家账号</strong><small>{{ setupAccountMessage }}</small></span></article></div>
          <div class="automatic-config-note"><AppIcon name="check" :size="18" /><span><strong>联机参数将自动配置</strong><small>无需填写服务器、STUN、中继或虚拟网卡参数。</small></span></div>
        </div>
        <div v-else key="complete" class="setup-content">
          <span class="setup-icon"><AppIcon name="check" :size="28" /></span><h1>准备进入联机大厅</h1><p>账号和联机环境均已验证，以后打开软件可以直接进入。</p>
          <div class="setup-review"><span>玩家账号<strong>@{{ setup.username.toLowerCase() }}</strong></span><span>账号操作<strong>{{ setupMode === 'register' ? '新账号已创建' : '已有账号已登录' }}</strong></span><span>账号验证<strong class="ready-text">验证通过</strong></span><span>联机环境<strong class="ready-text">检测通过</strong></span></div>
          <p v-if="serviceError" class="setup-error">{{ serviceError }}</p>
        </div>
        </Transition>
        <footer class="setup-actions"><button v-if="setupStep > 1 && setupStep < 4" class="button secondary" @click="previousSetupStep">{{ setupStep === 2 && setupRecovery ? '返回登录' : '返回' }}</button><button v-if="setupStep < 4" class="button primary" :disabled="checkingServer || (setupStep === 2 && !setupAccountValid)" @click="advanceSetup">{{ checkingServer ? (setupStep === 2 && setupRecovery ? '正在重置…' : setupStep === 3 ? '正在验证…' : '正在检测…') : setupStep === 1 ? '开始使用' : setupStep === 2 && setupRecovery ? '重置密码并继续' : setupStep === 3 ? '验证账号与联机环境' : '继续' }} <span>→</span></button><button v-else class="button primary" :disabled="busy || !setupVerified" @click="completeSetup">{{ busy ? '正在进入…' : '进入联机大厅' }} <span>→</span></button></footer>
      </section>
      <div class="setup-security"><span><AppIcon name="lock" :size="14" /> 端到端加密</span><span><AppIcon name="activity" :size="14" /> 低延迟架构</span></div>
    </main>

    <div v-else class="workspace">
      <aside class="sidebar">
        <div class="profile-card"><b>{{ initials(snapshot?.me.display_name) }}</b><span><strong>{{ snapshot?.me.display_name }}</strong><small><i></i> 在线</small></span></div>
        <nav aria-label="主导航"><button v-for="item in nav" :key="item.page" :title="item.label" :aria-current="activePage === item.page ? 'page' : undefined" :class="{ active: activePage === item.page }" @click="choosePage(item.page)"><AppIcon :name="item.icon" :size="21" /><span>{{ item.label }}</span><em v-if="item.page === 'friends' && snapshot?.incoming.length">{{ snapshot.incoming.length }}</em><em v-else-if="item.page === 'chat' && communicationBadge">{{ communicationBadge }}</em></button></nav>
        <div class="sidebar-spacer"></div>
        <button class="new-room-button" @click="showCreate = true"><AppIcon name="plus" :size="20" /> 创建房间</button>
        <div class="sidebar-status" :class="{ error: !!state?.error, connected: !state?.error }"><i></i><span>{{ state?.error ? '服务连接异常' : '协调服务已连接' }}</span></div>
      </aside>

      <main class="main-content">
        <div v-if="serviceError" class="error-banner" role="alert"><AppIcon name="alert" :size="16" /><span>{{ serviceError }}</span></div>

        <Transition name="page" mode="out-in">
        <div :key="pageTransitionKey" class="page-stage">
        <section v-if="activePage === 'home'" class="page home-page">
          <header class="home-header"><div><h1 class="greeting-title">{{ greeting }}</h1></div><span class="connection-chip" :class="selectedNetworkStatus"><i></i>{{ networkLabel }}</span></header>
          <div class="home-grid">
            <div class="home-main-grid">
              <button class="create-action" @click="showCreate = true"><span class="action-icon"><AppIcon name="plus" :size="26" /></span><div><h2>创建房间</h2><p>建立新的虚拟局域网，邀请好友一起联机。</p></div><b>立即开始 →</b></button>
              <article class="join-action"><span class="action-icon"><AppIcon name="room" :size="25" /></span><h2>加入房间</h2><form @submit.prevent="joinRoom"><input v-model="inviteCode" maxlength="8" autocapitalize="characters" spellcheck="false" placeholder="输入 8 位邀请码"><button class="button outline join-submit" :disabled="inviteCode.trim().length !== 8">确认加入</button></form></article>
              <article class="current-room-card"><span class="room-visual"><AppIcon name="activity" :size="34" /></span><template v-if="selectedRoom"><div class="room-summary"><span class="card-heading"><small>当前房间</small><h2>{{ selectedRoom.name }}</h2></span><p>{{ selectedMembers.filter(member => member.user.online).length }}/{{ selectedMembers.length }} 人在线 · {{ networkLabel }}</p></div><div class="room-actions"><button class="button primary" @click="openChatRoom(selectedRoom.id)">进入房间</button><button class="button secondary" :disabled="busy" @click="toggleTunnel">{{ network?.status !== 'stopped' ? '断开全局网络' : '连接全局网络' }}</button></div></template><div v-else class="room-summary empty"><h2>还没有聊天房间</h2><p>{{ networkLabel }}；你仍可在“链接”页查看所有在线设备。</p></div></article>
            </div>
            <aside class="home-side">
              <article class="side-card panel"><header><h3>在线好友</h3><span>{{ onlineFriends.length }} 人在线</span></header><div v-if="onlineFriends.length" class="online-list"><button v-for="friend in onlineFriends.slice(0, 4)" :key="friend.id" @click="choosePage('friends')"><b>{{ initials(friend.display_name) }}</b><span><strong>{{ friend.display_name }}</strong><small>在线 · 可以邀请联机</small></span><i></i></button></div><div v-else class="small-empty">暂时没有在线好友</div><button class="text-link" @click="choosePage('friends')">查看全部好友</button></article>
              <article class="side-card panel"><header><h3>最近访问的房间</h3><span>{{ rooms.length }} 个</span></header><div v-if="rooms.length" class="recent-list"><button v-for="room in rooms.slice(0, 3)" :key="room.id" @click="openChatRoom(room.id)"><span><strong>{{ room.name }}</strong><small>{{ memberCount(room) }} 位成员</small></span><em v-if="room.unread_count">{{ room.unread_count }} 条未读</em></button></div><div v-else class="small-empty">还没有访问过房间</div></article>
              <article class="service-summary panel" :class="{ failed: !!state?.error }"><span><AppIcon :name="state?.error ? 'alert' : 'check'" :size="20" /></span><div><strong>服务状态摘要</strong><small>{{ state?.error || '所有核心服务运行正常' }}</small></div></article>
            </aside>
          </div>
        </section>

        <section v-else-if="activePage === 'friends'" class="page friends-page">
          <header class="page-header"><div><span class="page-icon"><AppIcon name="users" :size="24" /></span><div><h1>好友列表</h1><p>查找好友，查看在线状态并邀请加入当前房间。</p></div></div><form class="friend-search" @submit.prevent="searchFriends"><AppIcon name="search" :size="18" /><input v-model="friendQuery" placeholder="按用户名搜索好友"><button>搜索</button></form></header>
          <div class="tabs"><button :class="{ active: friendTab === 'all' }" @click="friendTab = 'all'">全部好友</button><button :class="{ active: friendTab === 'pending' }" @click="friendTab = 'pending'">好友申请 <em v-if="(snapshot?.incoming.length || 0) + (snapshot?.outgoing.length || 0)">{{ (snapshot?.incoming.length || 0) + (snapshot?.outgoing.length || 0) }}</em></button></div>
          <div v-if="friendResults.length" class="search-results panel"><header><h3>搜索结果</h3><button class="text-link" @click="friendResults = []">清除</button></header><div><article v-for="user in friendResults" :key="user.id"><b>{{ initials(user.display_name) }}</b><span><strong>{{ user.display_name }}</strong><small>@{{ user.username }}</small></span><button class="button outline" @click="requestFriend(user.username)">添加好友</button></article></div></div>
          <template v-if="friendTab === 'pending'">
            <div v-if="snapshot?.incoming.length || snapshot?.outgoing.length" class="request-groups"><h3 v-if="snapshot?.incoming.length">收到的申请 — {{ snapshot.incoming.length }}</h3><div v-if="snapshot?.incoming.length" class="friend-grid"><article v-for="request in snapshot.incoming" :key="request.id"><b>{{ initials(request.user.display_name) }}</b><span><strong>{{ request.user.display_name }}</strong><small>@{{ request.user.username }} · 请求添加你为好友</small></span><div class="friend-actions"><button class="button primary" @click="acceptFriend(request.id)">接受</button><button class="button secondary danger" @click="removeFriendRequest(request.id, true)">拒绝</button></div></article></div><h3 v-if="snapshot?.outgoing.length">已发送 — {{ snapshot.outgoing.length }}</h3><div v-if="snapshot?.outgoing.length" class="friend-grid"><article v-for="request in snapshot.outgoing" :key="request.id"><b>{{ initials(request.user.display_name) }}</b><span><strong>{{ request.user.display_name }}</strong><small>@{{ request.user.username }} · 等待对方接受</small></span><button class="button secondary danger" @click="removeFriendRequest(request.id, false)">取消申请</button></article></div></div>
            <div v-else class="full-empty compact"><span><AppIcon name="check" :size="34" /></span><h1>没有好友申请</h1><p>收到和发出的申请会显示在这里。</p></div>
          </template>
          <template v-else>
            <div v-if="snapshot?.friends.length" class="friends-groups"><h3>在线 — {{ onlineFriends.length }}</h3><div class="friend-grid"><article v-for="friend in onlineFriends" :key="friend.id"><b>{{ initials(friend.display_name) }}</b><span><strong>{{ friend.display_name }}</strong><small><i></i> 在线</small></span><div class="friend-actions"><button v-if="isOwner && inviteCandidates.some(item => item.id === friend.id)" class="button outline" @click="inviteFriend(friend.id)">邀请</button><button class="icon-danger" title="删除好友" aria-label="删除好友" @click="removeFriend(friend)"><AppIcon name="trash" :size="15" /></button></div></article></div><h3>离线 — {{ (snapshot?.friends.length || 0) - onlineFriends.length }}</h3><div class="friend-grid offline"><article v-for="friend in snapshot?.friends.filter(item => !item.online)" :key="friend.id"><b>{{ initials(friend.display_name) }}</b><span><strong>{{ friend.display_name }}</strong><small>@{{ friend.username }}</small></span><button class="icon-danger" title="删除好友" aria-label="删除好友" @click="removeFriend(friend)"><AppIcon name="trash" :size="15" /></button></article></div></div>
            <div v-else class="full-empty compact"><span><AppIcon name="users" :size="36" /></span><h1>还没有好友</h1><p>在右上角输入用户名，找到朋友一起联机。</p></div>
          </template>
        </section>

        <section v-else-if="activePage === 'chat'" class="page chat-page">
          <template v-if="chatView === 'rooms'">
            <header class="page-header chat-lobby-header"><div><span class="page-icon"><AppIcon name="chat" :size="24" /></span><div><h1>聊天</h1><p>选择一个房间进入群聊，文件和语音都从会话内发起。</p></div></div><div><button class="button secondary" @click="showJoin = true">加入房间</button><button class="button primary" @click="showCreate = true">创建房间</button></div></header>
            <div v-if="rooms.length" class="chat-room-grid"><button v-for="room in rooms" :key="room.id" class="chat-room-tile" @click="openChatRoom(room.id)"><span class="room-tile-icon"><AppIcon name="activity" :size="28" /></span><span class="room-tile-copy"><strong>{{ room.name }}</strong><small>{{ memberCount(room) }} 位成员 · {{ room.members.filter(member => member.user.online).length }} 人在线</small></span><em v-if="room.unread_count">{{ room.unread_count }}</em><i>进入会话 →</i></button></div>
            <div v-else class="full-empty"><span><AppIcon name="chat" :size="38" /></span><h1>还没有聊天房间</h1><p>创建房间，或者使用朋友发来的邀请码加入。</p></div>
          </template>
          <template v-else-if="selectedRoom">
            <div class="conversation-toolbar"><button class="back-to-rooms" @click="chatView = 'rooms'"><AppIcon name="chevronLeft" :size="17" /> 全部房间</button><div><button @click="openFileTransfer()"><AppIcon name="folder" :size="17" /> 传输文件 <em v-if="pendingFiles">{{ pendingFiles }}</em></button><button @click="openVoiceDialer()"><AppIcon name="phone" :size="17" /> 语音通话</button><button v-if="isOwner" @click="showInvite = true"><AppIcon name="users" :size="17" /> 邀请成员</button></div></div>
            <div class="chat-shell chat-conversation-only">
              <section class="conversation"><header><div class="conversation-title"><b><AppIcon name="activity" :size="18" /></b><span><h2>{{ selectedRoom.name }}</h2><p>{{ selectedMembers.length }} 位群成员 · <AppIcon name="lock" :size="12" /> 消息端到端加密</p></span></div><span class="connection-chip" :class="selectedNetworkStatus"><i></i>{{ networkLabel }}</span></header><div class="messages" aria-live="polite"><div v-if="!messages.length" class="small-empty">还没有群消息，和大家打个招呼吧。</div><article v-for="message in messages" :key="message.id" :class="{ mine: message.sender.id === snapshot?.me.id, pending: message.pending, failed: message.failed }"><b>{{ initials(message.sender.display_name) }}</b><div><span><strong>{{ message.sender.display_name }}</strong><small>{{ message.pending ? '发送中…' : message.failed ? '发送失败' : formatTime(message.created_at) }}</small><button v-if="message.failed" class="retry-message" @click="retryMessage(message)">重试</button></span><p>{{ message.decryption_failed ? '此消息无法在本机解密' : message.text }}</p></div></article></div><form class="message-composer" @submit.prevent="sendChat"><div class="composer-tools"><button type="button" title="发送文件" @click="openFileTransfer()"><AppIcon name="folder" :size="18" /></button><button type="button" title="语音通话" @click="openVoiceDialer()"><AppIcon name="phone" :size="18" /></button><span>Enter 发送，Shift+Enter 换行</span></div><div class="composer-input"><textarea v-model="chatText" maxlength="2000" placeholder="输入消息…" aria-label="聊天消息" @keydown.enter.exact.prevent="sendChat"></textarea><button class="send-button" aria-label="发送消息" :disabled="!chatText.trim()">发送</button></div></form></section>
              <aside class="chat-members"><header>群成员 · {{ selectedMembers.length }}</header><div><article v-for="member in selectedMembers" :key="member.user.id"><b>{{ initials(member.user.display_name) }}</b><span><strong>{{ member.user.display_name }}</strong><small>{{ memberPath(member).label }} · {{ memberPath(member).ip }}</small></span><div v-if="member.user.id !== snapshot?.me.id && member.user.online" class="chat-member-actions"><button title="发送文件" @click="openFileTransfer(member.user.id)"><AppIcon name="folder" :size="14" /></button><button title="语音呼叫" @click="openVoiceDialer(member.user.id)"><AppIcon name="phone" :size="14" /></button></div><i :class="{ online: member.user.online }"></i></article></div><section class="group-info"><small>群邀请码</small><button @click="copyInvite"><strong>{{ selectedRoom.invite_code }}</strong><AppIcon name="copy" :size="14" /></button><span>文件自动保存到“下载\Virtual LAN”</span></section></aside>
            </div>
          </template>
        </section>

        <section v-else-if="activePage === 'links'" class="page links-page">
          <header class="page-header"><div><span class="page-icon"><AppIcon name="link" :size="24" /></span><div><h1>全局设备链接</h1><p>登录后自动加入同一个虚拟局域网；聊天房间不会改变或重启这些链接。</p></div></div><span class="connection-chip" :class="selectedNetworkStatus"><i></i>{{ currentNetworkLabel }}</span></header>
          <div class="link-toolbar panel"><label>网络范围<strong>{{ networkPolicyLabel }}</strong></label><div><span><small>本机虚拟 IP</small><strong>{{ networkConnected ? network?.virtual_ip || '正在分配' : '未连接' }}</strong></span><span><small>P2P 直连</small><strong>{{ network?.direct_peers || 0 }} 条</strong></span><span><small>中继状态</small><strong>{{ relaySummary }}</strong></span><span><small>Minecraft 局域网</small><strong>{{ network?.minecraft_lan_ready ? '房间发现已启用' : networkConnected ? '未启用 · 查看诊断' : '等待虚拟网卡' }}</strong></span></div><button class="button primary" :class="{ danger: network?.status !== 'stopped' }" :disabled="busy" @click="toggleTunnel">{{ network?.status !== 'stopped' ? '断开网络' : '重新连接' }}</button></div>
          <section class="link-members panel"><header><div><h2>授权设备</h2><p>{{ onlineNetworkPeers.length }} 台在线 · {{ network?.peers?.length || 0 }} 台远程设备</p></div></header><div class="link-member-grid"><article><div class="link-person"><b>{{ initials(snapshot?.me.display_name) }}</b><span><strong>{{ snapshot?.me.display_name }} <em>本机</em></strong><small>@{{ snapshot?.me.username }}</small></span></div><dl><div><dt>连接方式</dt><dd><i class="p2p"></i>{{ networkConnected ? '本机虚拟网卡' : '尚未连接' }}</dd></div><div><dt>虚拟 IP</dt><dd>{{ networkConnected ? network?.virtual_ip || '正在分配' : '—' }}</dd></div><div><dt>访问策略</dt><dd>{{ networkPolicyLabel }}</dd></div></dl></article><article v-for="peer in network?.peers || []" :key="peer.node_id" :class="{ offline: !peer.online }"><div class="link-person"><b>{{ initials(peer.name) }}</b><span><strong>{{ peer.name }}</strong><small>设备 {{ peer.node_id.slice(0, 12) }}</small></span></div><dl><div><dt>连接方式</dt><dd><i :class="peer.path"></i>{{ peerPathLabel(peer.path) }}</dd></div><div><dt>虚拟 IP</dt><dd>{{ peer.virtual_ip || '尚未分配' }}</dd></div><div><dt>连接端点</dt><dd>{{ peerEndpoint(peer.node_id, peer.path) }}</dd></div></dl></article></div><div v-if="networkConnected && !network?.peers?.length" class="small-empty">暂时没有其他授权设备；添加好友或加入共同房间后会自动获得访问权限。</div></section>
        </section>

        <section v-else class="page settings-page">
          <header class="page-header"><div><span class="page-icon"><AppIcon name="settings" :size="24" /></span><div><h1>设置与诊断</h1><p>账号、网络配置与排障信息集中在这里。</p></div></div><span class="connection-chip" :class="network?.status"><i></i>{{ currentNetworkLabel }}</span></header>
          <article class="panel repair-card update-card"><span class="repair-icon"><AppIcon name="download" :size="22" /></span><div><h2>安全更新</h2><p>{{ updateLabel }}</p><small>更新清单先验证 Ed25519 签名，安装包再校验 SHA-256 和 Windows Authenticode 签名；验证失败不会运行。</small></div><button class="button primary" :disabled="busy || !state?.update?.enabled" @click="handleUpdate">{{ state?.update?.available && state?.update?.downloaded ? '安装更新' : '检查更新' }}</button></article>
          <div class="tabs"><button :class="{ active: settingsTab === 'account' }" @click="settingsTab = 'account'">账号设置</button><button :class="{ active: settingsTab === 'network' }" @click="settingsTab = 'network'">网络配置</button><button :class="{ active: settingsTab === 'logs' }" @click="settingsTab = 'logs'">诊断日志</button></div>
          <article v-if="settingsTab === 'network'" class="panel game-profile-card"><header><div><h2>游戏网络配置</h2><p>只转发下列游戏声明的广播/组播发现包；普通未知广播会被丢弃，游戏单播仍走虚拟 IP。</p></div><span>{{ network?.game_profiles?.filter(profile => profile.ready).length || 0 }}/{{ network?.game_profiles?.length || 0 }} 就绪</span></header><div><article v-for="profile in network?.game_profiles || []" :key="profile.id" :class="{ ready: profile.ready }"><i></i><span><strong>{{ profile.name }}</strong><small>{{ profile.description }}</small><em v-for="port in profile.ports || []" :key="`${port.protocol}-${port.from}-${port.to}`">{{ gamePortLabel(port) }}</em></span><b>{{ profile.ready ? '已启用' : '等待网卡' }}</b></article></div></article>
          <div v-if="settingsTab === 'account'" class="settings-grid"><article class="panel account-card"><header><b>{{ initials(snapshot?.me.display_name) }}</b><span><h2>{{ snapshot?.me.display_name }}</h2><p>@{{ snapshot?.me.username }}</p></span><i></i></header><dl><div><dt>协调服务器</dt><dd>{{ state?.config.coordinator_url }}</dd></div><div><dt>虚拟网卡</dt><dd>{{ state?.config.tun_name }}</dd></div></dl><section class="account-devices"><h3>已绑定设备</h3><div v-for="device in state?.devices || []" :key="device.id"><span><strong>{{ device.current ? '当前设备' : device.id }}</strong><small>{{ device.id }}</small></span><button v-if="!device.current" class="text-link" :disabled="busy" @click="removeAccountDevice(device.id)">移除</button></div></section><button class="button secondary" @click="reconfigure">重新配置或切换账号</button></article><article class="panel setup-checks"><h2>系统检查</h2><article><i :class="{ ok: preflight?.runtime_ready }"></i><span><strong>Go 联机核心与 Wintun</strong><small>{{ preflight?.message }}</small></span></article><article><i :class="{ ok: preflight?.administrator }"></i><span><strong>管理员权限</strong><small>{{ preflight?.administrator ? '应用已获得虚拟网卡管理权限' : '请重新启动并同意 Windows 权限确认' }}</small></span></article><article><i :class="{ ok: selectedRoomConnected }"></i><span><strong>虚拟网络</strong><small>{{ networkLabel }}</small></span></article><button class="text-link" @click="refreshPreflight">重新检测</button></article><article class="panel close-behavior-card"><h2>关闭窗口时</h2><p>最小化按钮只会最小化。右上角关闭按钮与 Alt+F4 按下面的选择执行；托盘菜单“退出”始终会关闭虚拟网卡和程序。</p><label :class="{ active: closeBehavior === 'background' }"><input type="radio" name="close-behavior" value="background" :checked="closeBehavior === 'background'" @change="updateCloseBehavior('background')"><span><strong>后台运行</strong><small>隐藏到系统托盘，保留当前联机和虚拟网卡</small></span></label><label :class="{ active: closeBehavior === 'exit' }"><input type="radio" name="close-behavior" value="exit" :checked="closeBehavior === 'exit'" @change="updateCloseBehavior('exit')"><span><strong>直接关闭</strong><small>程序退出时同步断开联机核心和虚拟网卡</small></span></label></article></div>
          <div v-else-if="settingsTab === 'network'" class="settings-grid"><article class="panel config-card"><h2>自动网络配置</h2><label>协调服务器 URL<input :value="state?.config.coordinator_url" readonly></label><div class="config-pair"><label>STUN 地址<input :value="state?.config.stun" readonly></label><label>中继地址<input :value="state?.config.relay" readonly></label></div><p>旧版默认地址会在启动时自动升级；只有自建部署才需要手工修改。</p></article><article class="panel network-overview"><h2>当前连接</h2><div v-if="networkErrorHint && ['error', 'transport_only'].includes(network?.status || '')" class="network-warning"><AppIcon name="alert" :size="17" /><span><strong>虚拟网卡未就绪</strong><small>{{ networkErrorHint }}</small></span></div><dl><div><dt>虚拟网卡状态</dt><dd :class="network?.status">{{ currentNetworkLabel }}</dd></div><div><dt>虚拟 IP</dt><dd>{{ network?.status === 'connected' ? network.virtual_ip || '正在分配' : '未启用' }}</dd></div><div><dt>P2P 直连数量</dt><dd>{{ network?.direct_peers || 0 }}</dd></div><div><dt>标准 ICE</dt><dd>{{ iceConnectedCount ? `${iceConnectedCount} 条已连接` : '正在检查候选路径' }}</dd></div><div><dt>P2P 打洞地址</dt><dd>{{ currentDirectEndpointLabel }}</dd></div><div><dt>路由器端口映射</dt><dd>{{ portMappingLabel }}</dd></div><div><dt>Windows 防火墙</dt><dd>{{ state?.firewall?.rule_present ? '专用 UDP 规则正常' : state?.firewall?.error || '需要修复' }}</dd></div><div><dt>中继回退</dt><dd>{{ selectedRelayPath ? `${selectedRelayPath.region || '默认地区'} · ${selectedRelayPath.transport.toUpperCase()}` : network?.relay_available ? '服务器已确认' : '未确认可达' }}</dd></div></dl></article><article v-if="network?.relay_paths?.length" class="panel relay-score-card"><header><div><h2>实时中继线路评分</h2><p>综合延迟、抖动、丢包、传输方式和优先级自动选择；小幅波动不会频繁切线。</p></div><span>{{ selectedRelayPath ? `当前 ${selectedRelayPath.id}` : '等待健康线路' }}</span></header><div class="relay-score-list"><article v-for="path in network.relay_paths" :key="path.id" :class="{ selected: path.selected, unavailable: !path.available }"><i>{{ path.transport.toUpperCase() }}</i><span><strong>{{ path.region || '默认地区' }} · {{ path.id }}</strong><small>{{ path.address }}</small></span><em><strong>{{ path.score >= 0 ? path.score.toFixed(1) : '—' }}</strong><small>{{ relayQuality(path) }}</small></em></article></div></article><article class="panel repair-card"><span class="repair-icon"><AppIcon name="settings" :size="22" /></span><div><h2>修复 Windows 防火墙</h2><p>只为当前 client.exe 重建 UDP 入站和 NAT 穿透规则；不会关闭防火墙、开放固定端口或删除其他程序规则。</p><small>{{ state?.firewall?.rule_present ? '规则已启用并绑定当前程序路径。' : state?.firewall?.error || '检测到规则缺失或路径已变化。' }}</small></div><button class="button primary" :disabled="busy || !preflight?.administrator || state?.firewall?.rule_present" @click="repairFirewallRules">{{ state?.firewall?.rule_present ? '无需修复' : '一键修复' }}</button></article><article class="panel repair-card"><span class="repair-icon"><AppIcon name="settings" :size="22" /></span><div><h2>修复虚拟网卡</h2><p>停止本程序网络，检查固定网卡身份、官方 Wintun 驱动和数据环，清理 VirtualLAN 的旧 IP 与 Minecraft 路由，然后自动恢复连接。</p><small>{{ repairSummary || '只处理 VirtualLAN，不会删除 UU、VPN 或其他软件的虚拟网卡。' }}</small></div><button class="button primary" :disabled="busy || !preflight?.administrator" @click="repairVirtualAdapter">{{ busy && network?.status === 'repairing' ? '正在修复…' : '开始修复' }}</button></article></div>
          <div v-else class="logs-layout"><article class="panel diagnostics-summary"><h2>诊断摘要</h2><div><span>运行状态<strong>{{ network?.status }}</strong></span><span>虚拟 IP<strong>{{ network?.status === 'connected' ? network.virtual_ip || '正在分配' : '未启用' }}</strong></span><span>直连路径<strong>{{ network?.direct_peers || 0 }}</strong></span><span>打洞地址<strong>{{ currentDirectEndpointLabel }}</strong></span><span>中继状态<strong>{{ network?.relay_available ? '服务器已确认' : '未确认可达' }}</strong></span></div></article><article class="panel log-console"><header><h2>网络日志</h2><span>只用于排查连接问题</span></header><pre>{{ network?.logs?.join('\n') || '等待连接…' }}</pre></article></div>
        </section>
        </div>
        </Transition>
      </main>

      <footer class="statusbar"><span>Virtual LAN{{ appVersion ? ` v${appVersion}` : '' }} · {{ state?.error ? '服务异常' : '核心服务正常' }}</span><div><span>{{ selectedRoomConnected ? '虚拟网络已连接' : selectedRoomTransportOnly ? 'P2P 打洞已建立，虚拟网卡未启动' : '虚拟网络未连接' }}</span><b>{{ selectedRoomConnected ? network?.virtual_ip || '—' : selectedRoomTransportOnly ? directEndpointLabel : '—' }}</b></div></footer>
    </div>

    <Transition name="modal">
    <div v-if="showFileTransfer" class="modal-backdrop" @click.self="showFileTransfer = false">
      <section class="modal feature-modal file-transfer-modal" role="dialog" aria-modal="true" aria-label="文件传输"><button type="button" class="modal-close" aria-label="关闭" @click="showFileTransfer = false">×</button><header><span class="modal-icon"><AppIcon name="folder" :size="24" /></span><div><h2>传输文件</h2><p>选择房间成员，文件会自动保存到对方的“下载\Virtual LAN”。</p></div></header><div class="feature-modal-body"><aside class="recipient-picker"><h3>发送给</h3><button v-for="member in fileRecipients" :key="member.user.id" :class="{ selected: fileRecipient === member.user.id }" @click="fileRecipient = member.user.id"><b>{{ initials(member.user.display_name) }}</b><span><strong>{{ member.user.display_name }}</strong><small>{{ memberPath(member).label }} · {{ memberPath(member).ip }}</small></span><i></i></button><div v-if="!fileRecipients.length" class="small-empty">当前没有在线成员</div><button class="button primary choose-file-button" :disabled="!selectedRoomConnected || !fileRecipient" @click="sendFile"><AppIcon name="upload" :size="17" /> 选择文件并发送</button></aside><section class="compact-transfers"><h3>传输任务 <em>{{ activeTransfers.length }}</em></h3><div v-if="activeTransfers.length" class="transfer-list"><article v-for="item in activeTransfers" :key="item.id"><span class="file-type"><AppIcon :name="item.recipient_id === snapshot?.me.id ? 'download' : 'upload'" :size="20" /></span><div class="transfer-main"><header><span><strong>{{ item.file_name }}</strong><small>{{ formatBytes(item.size) }} · {{ transferStatus(item) }}</small></span><em>{{ item.local?.speed_bytes_per_second ? `${formatBytes(item.local.speed_bytes_per_second)}/s` : formatPath(item.transport_path) }}</em></header><div class="progress"><i :style="{ width: `${fileProgress(item)}%` }"></i></div></div><div class="transfer-actions"><button v-if="item.local?.status === 'transferring'" @click="fileAction('pause', item.id)">暂停</button><button v-if="['paused', 'failed'].includes(item.local?.status || '')" @click="fileAction('resume', item.id)">继续</button><button class="remove" @click="fileAction('cancel', item.id)">取消</button></div></article></div><div v-else class="small-empty">暂时没有传输任务</div><details v-if="transferHistory.length"><summary>历史记录（{{ transferHistory.length }}）</summary><div class="history-list"><article v-for="item in transferHistory.slice(0, 8)" :key="item.id"><span :class="item.local?.status || item.status"><AppIcon :name="(item.local?.status || item.status) === 'completed' ? 'check' : 'alert'" :size="16" /></span><div><strong>{{ item.file_name }}</strong><small>{{ formatBytes(item.size) }} · {{ transferStatus(item) }}</small></div></article></div></details></section></div></section>
    </div>
    </Transition>

    <Transition name="modal">
    <div v-if="showVoiceDialer" class="modal-backdrop" @click.self="showVoiceDialer = false">
      <section class="modal feature-modal voice-dialer" role="dialog" aria-modal="true" aria-label="发起语音通话"><button type="button" class="modal-close" aria-label="关闭" @click="showVoiceDialer = false">×</button><header><span class="modal-icon"><AppIcon name="phone" :size="24" /></span><div><h2>语音通话</h2><p>选择一位成员单独呼叫，或选择多人发起群组语音。</p></div></header><div class="voice-recipient-grid"><button v-for="member in fileRecipients" :key="member.user.id" :class="{ selected: voiceRecipients.includes(member.user.id) }" @click="toggleVoiceRecipient(member.user.id)"><b>{{ initials(member.user.display_name) }}</b><span><strong>{{ member.user.display_name }}</strong><small>{{ memberPath(member).label }}</small></span><i><AppIcon v-if="voiceRecipients.includes(member.user.id)" name="check" :size="13" /></i></button></div><div v-if="!fileRecipients.length" class="small-empty">当前没有可以呼叫的在线成员</div><footer><span>已选择 {{ voiceRecipients.length }} 人</span><button class="button primary" :disabled="!selectedRoomConnected || !voiceRecipients.length" @click="callSelectedMembers"><AppIcon name="phone" :size="17" /> {{ voiceRecipients.length > 1 ? '发起群组语音' : '呼叫成员' }}</button></footer></section>
    </div>
    </Transition>

    <Transition name="modal">
    <div v-if="voice.active.value" class="voice-overlay">
      <section class="voice-dialog" role="dialog" aria-modal="true" aria-label="语音通话"><header><div><AppIcon name="mic" :size="22" /><h2>语音通话</h2></div><span><i></i>{{ voice.statusLabel.value }}</span></header><div class="voice-person"><b :class="{ speaking: voice.state.speaking }">{{ initials(voice.state.peerName) }}</b><h3>{{ voice.state.peerName }}</h3><p>{{ voice.connected.value ? voice.state.duration : voice.statusLabel.value }}</p></div><div class="device-row"><label>麦克风<select v-model="voice.state.microphoneID" @change="voice.changeMicrophone"><option value="">系统默认麦克风</option><option v-for="device in voice.microphones.value" :key="device.deviceId" :value="device.deviceId">{{ device.label || '麦克风设备' }}</option></select></label><label>扬声器<select v-model="voice.state.speakerID" @change="voice.applySpeaker"><option value="">系统默认扬声器</option><option v-for="device in voice.speakers.value" :key="device.deviceId" :value="device.deviceId">{{ device.label || '扬声器设备' }}</option></select></label></div><div class="voice-actions"><button v-if="voice.incoming.value" class="accept-call" title="接听" aria-label="接听" @click="voice.acceptCall"><AppIcon name="phone" :size="23" /></button><button v-if="voice.incoming.value" class="hangup" title="拒绝" aria-label="拒绝" @click="voice.rejectCall"><AppIcon name="phoneOff" :size="23" /></button><template v-else><button :class="{ active: voice.state.muted }" :title="voice.state.muted ? '取消静音' : '静音'" :aria-label="voice.state.muted ? '取消静音' : '静音'" @click="voice.toggleMute"><AppIcon :name="voice.state.muted ? 'micOff' : 'mic'" :size="22" /></button><button class="hangup" title="挂断" aria-label="挂断" @click="voice.hangup"><AppIcon name="phoneOff" :size="24" /></button><button :class="{ active: voice.state.speakerMuted }" :title="voice.state.speakerMuted ? '恢复扬声器' : '静音扬声器'" :aria-label="voice.state.speakerMuted ? '恢复扬声器' : '静音扬声器'" @click="voice.toggleSpeaker"><AppIcon name="volume" :size="22" /></button></template></div><footer><span><AppIcon name="shield" :size="15" /> 麦克风仅在本次通话中使用</span><strong>{{ voice.state.quality }}</strong></footer><audio :ref="bindRemoteAudio" autoplay></audio></section>
    </div>
    </Transition>

    <div v-if="showCreate" class="modal-backdrop" @click.self="showCreate = false"><form class="modal" role="dialog" aria-modal="true" aria-labelledby="create-room-title" @submit.prevent="createRoom"><button type="button" class="modal-close" aria-label="关闭" @click="showCreate = false">×</button><span class="modal-icon"><AppIcon name="plus" :size="25" /></span><h2 id="create-room-title">创建新房间</h2><p>房间创建后会生成 8 位邀请码。</p><label>房间名称<input v-model="roomName" maxlength="48" autofocus placeholder="例如：周末联机"></label><button class="button primary" :disabled="busy || !roomName.trim()">{{ busy ? '正在创建…' : '创建房间' }}</button></form></div>
    <div v-if="showJoin" class="modal-backdrop" @click.self="showJoin = false"><form class="modal" role="dialog" aria-modal="true" aria-labelledby="join-room-title" @submit.prevent="joinRoom"><button type="button" class="modal-close" aria-label="关闭" @click="showJoin = false">×</button><span class="modal-icon"><AppIcon name="room" :size="25" /></span><h2 id="join-room-title">加入房间</h2><p>输入朋友分享的 8 位邀请码。</p><label>邀请码<input v-model="inviteCode" maxlength="8" autofocus autocapitalize="characters" spellcheck="false" placeholder="ABCD2345"></label><button class="button primary" :disabled="busy || inviteCode.trim().length !== 8">{{ busy ? '正在加入…' : '确认加入' }}</button></form></div>
    <div v-if="showInvite" class="modal-backdrop" @click.self="showInvite = false"><section class="modal" role="dialog" aria-modal="true" aria-labelledby="invite-friend-title"><button type="button" class="modal-close" aria-label="关闭" @click="showInvite = false">×</button><span class="modal-icon"><AppIcon name="users" :size="25" /></span><h2 id="invite-friend-title">邀请好友</h2><p>好友将直接加入“{{ selectedRoom?.name }}”。</p><div v-if="inviteCandidates.length" class="invite-list"><button v-for="friend in inviteCandidates" :key="friend.id" :disabled="busy" @click="inviteFriend(friend.id)"><b>{{ initials(friend.display_name) }}</b><span><strong>{{ friend.display_name }}</strong><small>{{ friend.online ? '在线' : '离线' }}</small></span><em>邀请</em></button></div><div v-else class="small-empty">没有可邀请的好友</div></section></div>

    <Transition name="toast"><div v-if="toastMessage" class="toast" :class="{ error: toastError }" :role="toastError ? 'alert' : 'status'" aria-live="polite"><AppIcon :name="toastError ? 'alert' : 'check'" :size="17" /><span>{{ toastMessage }}</span></div></Transition>
  </div>
</template>
