<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { EventsOn, Quit, WindowMinimise, WindowToggleMaximise } from '../wailsjs/runtime/runtime'
import AppIcon from './components/AppIcon.vue'
import { useVoice } from './composables/useVoice'
import { backend, visualPreview } from './services/backend'
import type { BackendEvent, BootstrapState, ChatMessage, CoordinatorCheck, FileTransfer, NetworkState, Page, PreflightState, RoomMemberView, RoomView, UserView } from './types'

const nav: { page: Page; label: string; icon: string }[] = [
  { page: 'home', label: 'é¦–é¡µ', icon: 'home' },
  { page: 'friends', label: 'å¥½å‹', icon: 'users' },
  { page: 'chat', label: 'èŠå¤©', icon: 'chat' },
  { page: 'links', label: 'é“¾æ¥', icon: 'link' },
  { page: 'settings', label: 'è®¾ç½®ä¸è¯Šæ–­', icon: 'settings' },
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
const setupAccountMessage = ref('ç­‰å¾…éªŒè¯è´¦å·')
const setupVerified = ref(false)
const setup = reactive({ coordinator_url: 'https://shuan.space', deployment_token: '', username: '', stun: 'node.shuan.space:3478,stun.l.google.com:19302,global.stun.twilio.com:3478', relay: 'udp://node.shuan.space:3479?id=server-103-udp&region=primary,quic://node.shuan.space:3480?id=server-103-quic&region=primary,wss://shuan.space/v1/relay?id=server-103-wss&region=primary', tun_name: 'VirtualLAN' })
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
const networkPolicyLabel = computed(() => network.value?.network_policy === 'account' ? 'ä»…æœ¬è´¦å·è®¾å¤‡' : network.value?.network_policy === 'all' ? 'æœåŠ¡å™¨å…¨éƒ¨è®¾å¤‡' : 'å¥½å‹ä¸å…±åŒæˆ¿é—´')
const relaySummary = computed(() => {
  const ready = [network.value?.udp_relay_ready && 'UDP', network.value?.quic_relay_ready && 'QUIC', network.value?.wss_relay_ready && 'WSS'].filter(Boolean)
  return ready.length ? `${ready.join(' / ')} å¯ç”¨` : 'æœªç¡®è®¤'
})
const selectedRelayPath = computed(() => (network.value?.relay_paths || []).find(path => path.selected))
const iceConnectedCount = computed(() => (network.value?.ice_paths || []).filter(path => ['connected', 'completed'].includes(path.state)).length)
const portMappingLabel = computed(() => {
  const mapping = network.value?.port_mapping
  if (!mapping?.enabled) return 'å·²å…³é—­'
  if (mapping.external) return `${(mapping.method || 'æ˜ å°„').toUpperCase()} Â· ${mapping.external}`
  if (mapping.error) return `æ¢æµ‹å¤±è´¥ Â· ${mapping.error}`
  return mapping.supported ? `${(mapping.protocols || []).join(' / ')} Â· ç­‰å¾…æ˜ å°„` : 'è·¯ç”±å™¨æœªæä¾›æ˜ å°„æœåŠ¡'
})
const updateLabel = computed(() => {
  const update = state.value?.update
  if (!update?.enabled) return update?.error || 'å½“å‰æ„å»ºæœªå¯ç”¨è‡ªåŠ¨æ›´æ–°'
  if (update.error) return `æ£€æŸ¥å¤±è´¥ Â· ${update.error}`
  if (update.available && update.downloaded) return `v${update.available_version} å·²éªŒè¯å¹¶ä¸‹è½½`
  if (update.available) return `å‘ç° v${update.available_version}`
  return update.checked_at ? `å½“å‰å·²æ˜¯æœ€æ–°ç‰ˆ Â· v${update.current_version}` : `å½“å‰ç‰ˆæœ¬ v${update.current_version}`
})
function relayQuality(path: NonNullable<NetworkState['relay_paths']>[number]) {
  if (!path.available) return 'ä¸å¯è¾¾'
  const loss = `${Math.max(0, path.loss * 100).toFixed(1)}%`
  return `${path.rtt_ms} ms Â· æŠ–åŠ¨ ${path.jitter_ms} ms Â· ä¸¢åŒ… ${loss}`
}
function gamePortLabel(port: { protocol: string; from: number; to: number; purpose: string }) {
  const number = port.from === port.to ? `${port.from}` : `${port.from}-${port.to}`
  return `${port.protocol.toUpperCase()} ${number} Â· ${port.purpose}`
}
const networkConnected = computed(() => network.value?.status === 'connected')
// The adapter belongs to one account-level mesh. Rooms only decide who may
// chat, call, and exchange files; selecting a room never restarts Wintun.
const selectedRoomConnected = computed(() => networkConnected.value)
const selectedRoomPunchReady = computed(() => (network.value?.direct_peers || 0) > 0)
const selectedRoomTransportOnly = computed(() => !selectedRoomConnected.value && selectedRoomPunchReady.value && ['starting', 'error', 'transport_only'].includes(network.value?.status || ''))
const selectedNetworkStatus = computed(() => selectedRoomTransportOnly.value ? 'transport_only' : network.value?.status || 'stopped')
const directEndpointLabel = computed(() => selectedRoomPunchReady.value ? Object.values(network.value?.direct_endpoints || {}).join('ã€') || 'å·²å»ºç«‹ç›´è¿' : 'â€”')
const currentDirectEndpointLabel = computed(() => Object.values(network.value?.direct_endpoints || {}).join('ã€') || 'â€”')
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
  if (selectedRoomConnected.value) return `å·²è¿æ¥ Â· ${network.value?.virtual_ip || 'æ­£åœ¨åˆ†é…åœ°å€'}`
  if (selectedRoomTransportOnly.value) return 'P2P æ‰“æ´æˆåŠŸ Â· è™šæ‹Ÿç½‘å¡å¤±è´¥'
  if (selectedNetworkStatus.value === 'starting') return 'æ­£åœ¨å»ºç«‹è¿æ¥'
  if (selectedNetworkStatus.value === 'error') return 'è¿æ¥å¼‚å¸¸'
  return 'ç­‰å¾…è”æœº'
})
const currentNetworkLabel = computed(() => {
  if (network.value?.status === 'connected') return `å·²è¿æ¥ Â· ${network.value.virtual_ip || 'æ­£åœ¨åˆ†é…åœ°å€'}`
  if (network.value?.status === 'transport_only') return 'P2P æ‰“æ´æˆåŠŸ Â· è™šæ‹Ÿç½‘å¡å¤±è´¥'
  if (network.value?.status === 'starting') return 'æ­£åœ¨å»ºç«‹è¿æ¥'
  if (network.value?.status === 'stopping') return 'æ­£åœ¨æ–­å¼€è¿æ¥'
  if (network.value?.status === 'repairing') return 'æ­£åœ¨ä¿®å¤è™šæ‹Ÿç½‘å¡'
  if (network.value?.status === 'error') return 'è¿æ¥å¼‚å¸¸'
  return 'ç­‰å¾…è”æœº'
})
const networkErrorHint = computed(() => {
  const raw = network.value?.last_error?.trim() || ''
  if (!raw) return selectedRoomTransportOnly.value || network.value?.status === 'transport_only' ? 'Wintun è™šæ‹Ÿç½‘å¡å°šæœªå°±ç»ªï¼Œè¯·æ‰“å¼€è¯Šæ–­æ—¥å¿—æŸ¥çœ‹åŸå› ' : ''
  const marker = 'start virtual adapter:'
  const markerIndex = raw.indexOf(marker)
  return markerIndex >= 0 ? raw.slice(markerIndex + marker.length).trim() : raw
})
const greeting = computed(() => {
  const hour = new Date().getHours()
  return `${hour < 6 ? 'å¤œæ·±äº†' : hour < 12 ? 'ä¸Šåˆå¥½' : hour < 18 ? 'ä¸‹åˆå¥½' : 'æ™šä¸Šå¥½'}ï¼Œ${snapshot.value?.me.display_name || 'ç©å®¶'}`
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
    if (!ready) throw new Error('è”æœºæ ¸å¿ƒå¯åŠ¨è¶…æ—¶ï¼Œè¯·é‡æ–°å¯åŠ¨ç¨‹åºæˆ–æ£€æŸ¥å®‰å…¨è½¯ä»¶æ‹¦æˆª')
    await refresh(true)
    if (!state.value) throw new Error(serviceError.value || 'æ— æ³•è¯»å–è”æœºå¤§å…çŠ¶æ€')
    preflight.value×Ï;ŞÚ$z{-®éÜj×Ò'WFFT6Æ÷6T&V†f–÷"‚vW†—Br’#ãÇ7ããÇ7G&öæsîy»Nhê^X[>™zÓÂ÷7G&öæsãÇ6ÖÆÃîzˆ¾[¨ş˜X{®i{nYÎjÚ^ijŞ[ÈˆNiË®j[ø>Y(Î‰™®h¹ş{ÙXÚÂ÷6ÖÆÃãÂ÷7ããÂöÆ&VÃãÂö'F–6ÆSãÂöF—càĞ¢ÆF—bbÖVÇ6RÖ–cÒ'6WGF–æw5F"ÓÓÒvæWGv÷&²r"6Æ73Ò'6WGF–æw2Öw&–B#ãÆ'F–6ÆR6Æ73Ò'æVÂ6öæf–rÖ6&B#ãÆƒ#îˆz®Xª{Ù{¹Î˜XŞ{ÚãÂöƒ#ãÆÆ&VÃîXØş‹>iÈŞXªYš‚U$ÃÆ–çWB§fÇVSÒ'7FFSòæ6öæf–ræ6ö÷&F–æF÷%÷W&Â"&VFöæÇ“ãÂöÆ&VÃãÆF—b6Æ73Ò&6öæf–r×—"#ãÆÆ&VÃå5ETâYËYØÆ–çWB§fÇVSÒ'7FFSòæ6öæf–rç7GVâ"&VFöæÇ“ãÂöÆ&VÃãÆÆ&VÃîKŠŞ{º~YËYØÆ–çWB§fÇVSÒ'7FFSòæ6öæf–rç&VÆ’"&VFöæÇ“ãÂöÆ&VÃãÂöF—cãÇîiz~x˜›¹ŠêNYËYØKÉ®YÊY
şXªi{nˆz®XªXØ~{ª~ûÉ¾Xú®iÈˆz®[»®˜:{Û.h˜Ş™ÈŠhh˜¾[z^KúîiK8#Â÷ãÂö'F–6ÆSãÆ'F–6ÆR6Æ73Ò'æVÂæWGv÷&²Ö÷fW'f–Wr#ãÆƒ#î[Ù>X˜Ş‹ùîhêSÂöƒ#ãÆF—bbÖ–cÒ&æWGv÷&´W'&÷$†–çBbb²vW'&÷"rÂwG&ç7÷'EööæÇ’uÒæ–æ6ÇVFW2†æWGv÷&³òç7FGW2ÇÂrr’"6Æ73Ò&æWGv÷&²×v&æ–ær#ãÄ–6öâæÖSÒ&ÆW'B"§6—¦SÒ#r"óãÇ7ããÇ7G&öæsî‰™®h¹ş{ÙXÚiÊ®[{º£Â÷7G&öæsãÇ6ÖÆÃç·²æWGv÷&´W'&÷$†–çB×ÓÂ÷6ÖÆÃãÂ÷7ããÂöF—cãÆFÃãÆF—cãÆGCî‰™®h¹ş{ÙXÚx«nhÂöGCãÆFB¦6Æ73Ò&æWGv÷&³òç7FGW2#ç·²7W'&VçDæWGv÷&´Æ&VÂ×ÓÂöFCãÂöF—cãÆF—cãÆGCî‰™®h¹ò•ÂöGCãÆFCç·²æWGv÷&³òç7FGW2ÓÓÒv6öææV7FVBròæWGv÷&²çf—'GVÅö—ÇÂ~jÚ>YÊXˆn˜XÒr¢~iÊ®Y
şyJ‚r×ÓÂöFCãÂöF—cãÆF—cãÆGCå%y»N‹ùîi[˜xóÂöGCãÆFCç·²æWGv÷&³òæF—&V7E÷VW'2ÇÂ×ÓÂöFCãÂöF—cãÆF—cãÆGCîj~Xxb”4SÂöGCãÆFCç·²–6T6öææV7FVD6÷VçBòG¶–6T6öææV7FVD6÷VçGÒiÚ[{.‹ùîhêV¢~jÚ>YÊj8iú^X	˜‹zş[èBr×ÓÂöFCãÂöF—cãÆF—cãÆGCå%h™>kIîYËYØÂöGCãÆFCç·²7W'&VçDF—&V7DVæGö–çDÆ&VÂ×ÓÂöFCãÂöF—cãÆF—cãÆGCî‹zşyKYšzºşXú>iŠ[CÂöGCãÆFCç·²÷'DÖ–ætÆ&VÂ×ÓÂöFCãÂöF—cãÆF—cãÆGCåv–æF÷w2™‹.x¾Z)“ÂöGCãÆFCç·²7FFSòæf—&WvÆÃòç'VÆU÷&W6VçBò~K‰>yJ‚TEŠxNX‰jÚ>[‹‚r¢7FFSòæf—&WvÆÃòæW'&÷"ÇÂ~™ÈŠhKúîZHÒr×ÓÂöFCãÂöF—cãÆF—cãÆGCîKŠŞ{º~Y¹î˜ÂöGCãÆFCç·²6VÆV7FVE&VÆ•F‚òG·6VÆV7FVE&VÆ•F‚ç&Vv–öâÇÂ~›¹ŠêNYËXË¢wÒ+rG·6VÆV7FVE&VÆ•F‚çG&ç7÷'BçFõWW$66R‚—Ö¢æWGv÷&³òç&VÆ•öf–Æ&ÆRò~iÈŞXªYš[{.zîŠêBr¢~iÊ®zîŠêNXúş‹ëâr×ÓÂöFCãÂöF—cãÂöFÃãÂö'F–6ÆSãÆ'F–6ÆRbÖ–cÒ&æWGv÷&³òç&VÆ•÷F‡3òæÆVæwF‚"6Æ73Ò'æVÂ&VÆ’×66÷&RÖ6&B#ãÆ†VFW#ãÆF—cãÆƒ#îZéîi{nKŠŞ{º~{«ş‹zşŠøNXˆcÂöƒ#ãÇî{»ÎY[»n‹ùş8h©nXª8KŠ.XÈ^8KÊ‹é>ik[ÈşY(ÎKÉXX{ª~ˆz®Xª˜hºûÉ¾[ş[˜^k:.XªKˆŞKÉ®š){˜Xˆ~{«ş8#Â÷ãÂöF—cãÇ7ãç·²6VÆV7FVE&VÆ•F‚ò[Ù>X˜ÒG·6VÆV7FVE&VÆ•F‚æ–GÖ¢~zØ[è^X^[«~{«ş‹zòr×ÓÂ÷7ããÂö†VFW#ãÆF—b6Æ73Ò'&VÆ’×66÷&RÖÆ—7B#ãÆ'F–6ÆRbÖf÷#Ò'F‚–âæWGv÷&²ç&VÆ•÷F‡2"¦¶W“Ò'F‚æ–B"¦6Æ73Ò'²6VÆV7FVC¢F‚ç6VÆV7FVBÂVæf–Æ&ÆS¢F‚æf–Æ&ÆRÒ#ãÆ“ç·²F‚çG&ç7÷'BçFõWW$66R‚’×ÓÂö“ãÇ7ããÇ7G&öæsç·²F‚ç&Vv–öâÇÂ~›¹ŠêNYËXË¢r×Ò+r·²F‚æ–B×ÓÂ÷7G&öæsãÇ6ÖÆÃç·²F‚æFG&W72×ÓÂ÷6ÖÆÃãÂ÷7ããÆVÓãÇ7G&öæsç·²F‚ç66÷&RãÒòF‚ç66÷&RçFôf—†VBƒ’¢~(	Br×ÓÂ÷7G&öæsãÇ6ÖÆÃç·²&VÆ•VÆ—G’‡F‚’×ÓÂ÷6ÖÆÃãÂöVÓãÂö'F–6ÆSãÂöF—cãÂö'F–6ÆSãÆ'F–6ÆR6Æ73Ò'æVÂ&W—"Ö6&B#ãÇ7â6Æ73Ò'&W—"Ö–6öâ#ãÄ–6öâæÖSÒ'6WGF–æw2"§6—¦SÒ##""óãÂ÷7ããÆF—cãÆƒ#îKúîZHÒv–æF÷w2™‹.x¾Z)“Âöƒ#ãÇîXú®K‹®[Ù>X˜Ò6Æ–VçBæW†R˜xŞ[»¢TEXZ^z¹Y(ÂäBz›ş˜şŠxNX‰ûÉ¾KˆŞKÉ®X[>™zŞ™‹.x¾Z)8[ÈiKîY»®Zé®zºşXú>h‰nXŠ™šNX[nK¹nzˆ¾[¨şŠxNX‰8#Â÷ãÇ6ÖÆÃç·²7FFSòæf—&WvÆÃòç'VÆU÷&W6VçBò~ŠxNX‰[{.Y
şyJ[›n{¹Zé®[Ù>X˜Şzˆ¾[¨ş‹zş[èN8"r¢7FFSòæf—&WvÆÃòæW'&÷"ÇÂ~j8kX¾X‹ŠxNX‰{Ë®ZKh‰n‹zş[èN[{.XùXÉn8"r×ÓÂ÷6ÖÆÃãÂöF—cãÆ'WGFöâ6Æ73Ò&'WGFöâ&–Ö'’"¦F—6&ÆVCÒ&'W7’ÇÂ&VfÆ–v‡CòæFÖ–æ—7G&F÷"ÇÂ7FFSòæf—&WvÆÃòç'VÆU÷&W6VçB"6Æ–6³Ò'&W—$f—&WvÆÅ'VÆW2#ç·²7FFSòæf—&WvÆÃòç'VÆU÷&W6VçBò~iz™ÈKúîZHÒr¢~Kˆ™JîKúîZHÒr×ÓÂö'WGFöããÂö'F–6ÆSãÆ'F–6ÆR6Æ73Ò'æVÂ&W—"Ö6&B#ãÇ7â6Æ73Ò'&W—"Ö–6öâ#ãÄ–6öâæÖSÒ'6WGF–æw2"§6—¦SÒ##""óãÂ÷7ããÆF—cãÆƒ#îKúîZHŞ‰™®h¹ş{ÙXÚÂöƒ#ãÇîXÎjÚ.iÊÎzˆ¾[¨ş{Ù{¹ÎûÈÎj8iú^Y»®Zé®{ÙXÚ‹ª¾K»Ş8Zéik’v–çGVâš›XªY(Îi[hÚîxêşûÈÎkˆ^ybf—'GVÄÄây¨Nizr•KˆâÖ–æV7&gB‹zşyKûÈÎxKnYîˆz®Xªh.ZHŞ‹ùîhê^8#Â÷ãÇ6ÖÆÃç·²&W—%7VÖÖ'’ÇÂ~Xú®ZHNybf—'GVÄÄîûÈÎKˆŞKÉ®XŠ™šBU^8eâh‰nX[nK¹n‹ÚşK»ny¨N‰™®h¹ş{ÙXÚ8"r×ÓÂ÷6ÖÆÃãÂöF—cãÆ'WGFöâ6Æ73Ò&'WGFöâ&–Ö'’"¦F—6&ÆVCÒ&'W7’ÇÂ&VfÆ–v‡CòæFÖ–æ—7G&F÷""6Æ–6³Ò'&W—%f—'GVÄFFW"#ç·²'W7’bbæWGv÷&³òç7FGW2ÓÓÒw&W—&–ærrò~jÚ>YÊKúîZHŞ(
br¢~[ÈZx¾KúîZHÒr×ÓÂö'WGFöããÂö'F–6ÆSãÂöF—cà¢ÆF—bbÖVÇ6R6Æ73Ò&Æöw2ÖÆ–÷WB#ãÆ'F–6ÆR6Æ73Ò'æVÂF–væ÷7F–72×7VÖÖ'’#ãÆƒ#îŠø®ijŞiŠhÂöƒ#ãÆF—cãÇ7ãî‹ùŠÎx«nhÇ7G&öæsç·²æWGv÷&³òç7FGW2×ÓÂ÷7G&öæsãÂ÷7ããÇ7ãî‰™®h¹ò•Ç7G&öæsç·²æWGv÷&³òç7FGW2ÓÓÒv6öææV7FVBròæWGv÷&²çf—'GVÅö—ÇÂ~jÚ>YÊXˆn˜XÒr¢~iÊ®Y
şyJ‚r×ÓÂ÷7G&öæsãÂ÷7ããÇ7ãîy»N‹ùî‹zş[èCÇ7G&öæsç·²æWGv÷&³òæF—&V7E÷VW'2ÇÂ×ÓÂ÷7G&öæsãÂ÷7ããÇ7ãîh™>kIîYËYØÇ7G&öæsç·²7W'&VçDF—&V7DVæGö–çDÆ&VÂ×ÓÂ÷7G&öæsãÂ÷7ããÇ7ãîKŠŞ{º~x«nhÇ7G&öæsç·²æWGv÷&³òç&VÆ•öf–Æ&ÆRò~iÈŞXªYš[{.zîŠêBr¢~iÊ®zîŠêNXúş‹ëâr×ÓÂ÷7G&öæsãÂ÷7ããÂöF—cãÂö'F–6ÆSãÆ'F–6ÆR6Æ73Ò'æVÂÆörÖ6öç6öÆR#ãÆ†VFW#ãÆƒ#î{Ù{¹Îiz^[ùsÂöƒ#ãÇ7ãîXú®yJK¨îhé.iú^‹ùîhê^™zîš)ƒÂ÷7ããÂö†VFW#ãÇ&Sç·²æWGv÷&³òæÆöw3òæ¦ö–â‚uÆâr’ÇÂ~zØ[è^‹ùîhê^(
br×ÓÂ÷&SãÂö'F–6ÆSãÂöF—càĞ¢Â÷6V7F–öãàĞ¢ÂöF—càĞ¢ÂõG&ç6—F–öãàĞ¢ÂöÖ–ãàĞ Ğ¢Æfö÷FW"6Æ73Ò'7FGW6&"#ãÇ7ãåf—'GVÂÄç·²fW'6–öâòbG¶fW'6–öçÖ¢rr×Ò+r·²7FFSòæW'&÷"ò~iÈŞXª[È.[‹‚r¢~j[ø>iÈŞXªjÚ>[‹‚r×ÓÂ÷7ããÆF—cãÇ7ãç·²6VÆV7FVE&ööÔ6öææV7FVBò~‰™®h¹ş{Ù{¹Î[{.‹ùîhêRr¢6VÆV7FVE&ööÕG&ç7÷'DöæÇ’òu%h™>kIî[{.[»®z¸¾ûÈÎ‰™®h¹ş{ÙXÚiÊ®Y
şXª‚r¢~‰™®h¹ş{Ù{¹ÎiÊ®‹ùîhêRr×ÓÂ÷7ããÆ#ç·²6VÆV7FVE&ööÔ6öææV7FVBòæWGv÷&³òçf—'GVÅö—ÇÂ~(	Br¢6VÆV7FVE&ööÕG&ç7÷'DöæÇ’òF—&V7DVæGö–çDÆ&VÂ¢~(	Br×ÓÂö#ãÂöF—cãÂöfö÷FW#àĞ¢ÂöF—càĞ Ğ¢ÅG&ç6—F–öâæÖSÒ&ÖöFÂ#àĞ¢ÆF—bbÖ–cÒ'6†÷tf–ÆUG&ç6fW""6Æ73Ò&ÖöFÂÖ&6¶G&÷"6Æ–6²ç6VÆcÒ'6†÷tf–ÆUG&ç6fW"ÒfÇ6R#àĞ¢Ç6V7F–öâ6Æ73Ò&ÖöFÂfVGW&RÖÖöFÂf–ÆR×G&ç6fW"ÖÖöFÂ"&öÆSÒ&F–Æör"&–ÖÖöFÃÒ'G'VR"&–ÖÆ&VÃÒ.ih~K»nKÊ‹é2#ãÆ'WGFöâG—SÒ&'WGFöâ"6Æ73Ò&ÖöFÂÖ6Æ÷6R"&–ÖÆ&VÃÒ.X[>™zÒ"6Æ–6³Ò'6†÷tf–ÆUG&ç6fW"ÒfÇ6R#ì9sÂö'WGFöããÆ†VFW#ãÇ7â6Æ73Ò&ÖöFÂÖ–6öâ#ãÄ–6öâæÖSÒ&föÆFW""§6—¦SÒ##B"óãÂ÷7ããÆF—cãÆƒ#îKÊ‹é>ih~K»cÂöƒ#ãÇî˜hºh‹ş™{Nh‰YûÈÎih~K»nKÉ®ˆz®XªKùŞZÙX‹Zûiky¨N(	ÎKˆ¾‹ÛÕÅf—'GVÂÄî(	Ş8#Â÷ãÂöF—cãÂö†VFW#ãÆF—b6Æ73Ò&fVGW&RÖÖöFÂÖ&öG’#ãÆ6–FR6Æ73Ò'&V6—–VçB×–6¶W"#ãÆƒ3îXù˜{¹“Âöƒ3ãÆ'WGFöâbÖf÷#Ò&ÖVÖ&W"–âf–ÆU&V6—–VçG2"¦¶W“Ò&ÖVÖ&W"çW6W"æ–B"¦6Æ73Ò'²6VÆV7FVC¢f–ÆU&V6—–VçBÓÓÒÖVÖ&W"çW6W"æ–BÒ"6Æ–6³Ò&f–ÆU&V6—–VçBÒÖVÖ&W"çW6W"æ–B#ãÆ#ç·²–æ—F–Ç2†ÖVÖ&W"çW6W"æF—7Æ•öæÖR’×ÓÂö#ãÇ7ããÇ7G&öæsç·²ÖVÖ&W"çW6W"æF—7Æ•öæÖR×ÓÂ÷7G&öæsãÇ6ÖÆÃç·²ÖVÖ&W%F‚†ÖVÖ&W"’æÆ&VÂ×Ò+r·²ÖVÖ&W%F‚†ÖVÖ&W"’æ—×ÓÂ÷6ÖÆÃãÂ÷7ããÆ“ãÂö“ãÂö'WGFöããÆF—bbÖ–cÒ"f–ÆU&V6—–VçG2æÆVæwF‚"6Æ73Ò'6ÖÆÂÖV×G’#î[Ù>X˜Şk*iÈYÊ{«şh‰YƒÂöF—cãÆ'WGFöâ6Æ73Ò&'WGFöâ&–Ö'’6†ö÷6RÖf–ÆRÖ'WGFöâ"¦F—6&ÆVCÒ"6VÆV7FVE&ööÔ6öææV7FVBÇÂf–ÆU&V6—–VçB"6Æ–6³Ò'6VæDf–ÆR#ãÄ–6öâæÖSÒ'WÆöB"§6—¦SÒ#r"óâ˜hºih~K»n[›nXù˜Âö'WGFöããÂö6–FSãÇ6V7F–öâ6Æ73Ò&6ö×7B×G&ç6fW'2#ãÆƒ3îKÊ‹é>K»¾XªÆVÓç·²7F—fUG&ç6fW'2æÆVæwF‚×ÓÂöVÓãÂöƒ3ãÆF—bbÖ–cÒ&7F—fUG&ç6fW'2æÆVæwF‚"6Æ73Ò'G&ç6fW"ÖÆ—7B#ãÆ'F–6ÆRbÖf÷#Ò&—FVÒ–â7F—fUG&ç6fW'2"¦¶W“Ò&—FVÒæ–B#ãÇ7â6Æ73Ò&f–ÆR×G—R#ãÄ–6öâ¦æÖSÒ&—FVÒç&V6—–VçEö–BÓÓÒ6æ6†÷CòæÖRæ–BòvF÷væÆöBr¢wWÆöBr"§6—¦SÒ##"óãÂ÷7ããÆF—b6Æ73Ò'G&ç6fW"ÖÖ–â#ãÆ†VFW#ãÇ7ããÇ7G&öæsç·²—FVÒæf–ÆUöæÖR×ÓÂ÷7G&öæsãÇ6ÖÆÃç·²f÷&ÖD'—FW2†—FVÒç6—¦R’×Ò+r·²G&ç6fW%7FGW2†—FVÒ’×ÓÂ÷6ÖÆÃãÂ÷7ããÆVÓç·²—FVÒæÆö6Ãòç7VVEö'—FW5÷W%÷6V6öæBòG¶f÷&ÖD'—FW2†—FVÒæÆö6Âç7VVEö'—FW5÷W%÷6V6öæB—Ò÷6¢f÷&ÖEF‚†—FVÒçG&ç7÷'E÷F‚’×ÓÂöVÓãÂö†VFW#ãÆF—b6Æ73Ò'&öw&W72#ãÆ’§7G–ÆSÒ'²v–GFƒ¢G¶f–ÆU&öw&W72†—FVÒ—ÒVÒ#ãÂö“ãÂöF—cãÂöF—cãÆF—b6Æ73Ò'G&ç6fW"Ö7F–öç2#ãÆ'WGFöâbÖ–cÒ&—FVÒæÆö6Ãòç7FGW2ÓÓÒwG&ç6fW'&–ærr"6Æ–6³Ò&f–ÆT7F–öâ‚wW6RrÂ—FVÒæ–B’#îi¨.XÃÂö'WGFöããÆ'WGFöâbÖ–cÒ%²wW6VBrÂvf–ÆVBuÒæ–æ6ÇVFW2†—FVÒæÆö6Ãòç7FGW2ÇÂrr’"6Æ–6³Ò&f–ÆT7F–öâ‚w&W7VÖRrÂ—FVÒæ–B’#î{º~{ºÓÂö'WGFöããÆ'WGFöâ6Æ73Ò'&VÖ÷fR"6Æ–6³Ò&f–ÆT7F–öâ‚v6æ6VÂrÂ—FVÒæ–B’#îXùnkhƒÂö'WGFöããÂöF—cãÂö'F–6ÆSãÂöF—cãÆF—bbÖVÇ6R6Æ73Ò'6ÖÆÂÖV×G’#îi¨.i{nk*iÈKÊ‹é>K»¾XªÂöF—cãÆFWF–Ç2bÖ–cÒ'G&ç6fW$†—7F÷'’æÆVæwF‚#ãÇ7VÖÖ'“îXènXû.Šë[Ù^ûÈ‡·²G&ç6fW$†—7F÷'’æÆVæwF‚×ŞûÈ“Â÷7VÖÖ'“ãÆF—b6Æ73Ò&†—7F÷'’ÖÆ—7B#ãÆ'F–6ÆRbÖf÷#Ò&—FVÒ–âG&ç6fW$†—7F÷'’ç6Æ–6RƒÂ‚’"¦¶W“Ò&—FVÒæ–B#ãÇ7â¦6Æ73Ò&—FVÒæÆö6Ãòç7FGW2ÇÂ—FVÒç7FGW2#ãÄ–6öâ¦æÖSÒ"†—FVÒæÆö6Ãòç7FGW2ÇÂ—FVÒç7FGW2’ÓÓÒv6ö×ÆWFVBròv6†V6²r¢vÆW'Br"§6—¦SÒ#b"óãÂ÷7ããÆF—cãÇ7G&öæsç·²—FVÒæf–ÆUöæÖR×ÓÂ÷7G&öæsãÇ6ÖÆÃç·²f÷&ÖD'—FW2†—FVÒç6—¦R’×Ò+r·²G&ç6fW%7FGW2†—FVÒ’×ÓÂ÷6ÖÆÃãÂöF—cãÂö'F–6ÆSãÂöF—cãÂöFWF–Ç3ãÂ÷6V7F–öããÂöF—cãÂ÷6V7F–öãàĞ¢ÂöF—càĞ¢ÂõG&ç6—F–öãàĞ Ğ¢ÅG&ç6—F–öâæÖSÒ&ÖöFÂ#àĞ¢ÆF—bbÖ–cÒ'6†÷ufö–6TF–ÆW""6Æ73Ò&ÖöFÂÖ&6¶G&÷"6Æ–6²ç6VÆcÒ'6†÷ufö–6TF–ÆW"ÒfÇ6R#àĞ¢Ç6V7F–öâ6Æ73Ò&ÖöFÂfVGW&RÖÖöFÂfö–6RÖF–ÆW""&öÆSÒ&F–Æör"&–ÖÖöFÃÒ'G'VR"&–ÖÆ&VÃÒ.Xù‹[~ŠúŞ™û>˜	®ŠùÒ#ãÆ'WGFöâG—SÒ&'WGFöâ"6Æ73Ò&ÖöFÂÖ6Æ÷6R"&–ÖÆ&VÃÒ.X[>™zÒ"6Æ–6³Ò'6†÷ufö–6TF–ÆW"ÒfÇ6R#ì9sÂö'WGFöããÆ†VFW#ãÇ7â6Æ73Ò&ÖöFÂÖ–6öâ#ãÄ–6öâæÖSÒ'†öæR"§6—¦SÒ##B"óãÂ÷7ããÆF—cãÆƒ#îŠúŞ™û>˜	®ŠùÓÂöƒ#ãÇî˜hºKˆKØŞh‰YXÙ^xºÎYÎXú¾ûÈÎh‰n˜hºZI®K«®Xù‹[~{êN{¸NŠúŞ™û>8#Â÷ãÂöF—cãÂö†VFW#ãÆF—b6Æ73Ò'fö–6R×&V6—–VçBÖw&–B#ãÆ'WGFöâbÖf÷#Ò&ÖVÖ&W"–âf–ÆU&V6—–VçG2"¦¶W“Ò&ÖVÖ&W"çW6W"æ–B"¦6Æ73Ò'²6VÆV7FVC¢fö–6U&V6—–VçG2æ–æ6ÇVFW2†ÖVÖ&W"çW6W"æ–B’Ò"6Æ–6³Ò'FövvÆUfö–6U&V6—–VçB†ÖVÖ&W"çW6W"æ–B’#ãÆ#ç·²–æ—F–Ç2†ÖVÖ&W"çW6W"æF—7Æ•öæÖR’×ÓÂö#ãÇ7ããÇ7G&öæsç·²ÖVÖ&W"çW6W"æF—7Æ•öæÖR×ÓÂ÷7G&öæsãÇ6ÖÆÃç·²ÖVÖ&W%F‚†ÖVÖ&W"’æÆ&VÂ×ÓÂ÷6ÖÆÃãÂ÷7ããÆ“ãÄ–6öâbÖ–cÒ'fö–6U&V6—–VçG2æ–æ6ÇVFW2†ÖVÖ&W"çW6W"æ–B’"æÖSÒ&6†V6²"§6—¦SÒ#2"óãÂö“ãÂö'WGFöããÂöF—cãÆF—bbÖ–cÒ"f–ÆU&V6—–VçG2æÆVæwF‚"6Æ73Ò'6ÖÆÂÖV×G’#î[Ù>X˜Şk*iÈXúşKº^YÎXú¾y¨NYÊ{«şh‰YƒÂöF—cãÆfö÷FW#ãÇ7ãî[{.˜hº’·²fö–6U&V6—–VçG2æÆVæwF‚×ÒK«£Â÷7ããÆ'WGFöâ6Æ73Ò&'WGFöâ&–Ö'’"¦F—6&ÆVCÒ"6VÆV7FVE&ööÔ6öææV7FVBÇÂfö–6U&V6—–VçG2æÆVæwF‚"6Æ–6³Ò&6ÆÅ6VÆV7FVDÖVÖ&W'2#ãÄ–6öâæÖSÒ'†öæR"§6—¦SÒ#r"óâ·²fö–6U&V6—–VçG2æÆVæwF‚âò~Xù‹[~{êN{¸NŠúŞ™û2r¢~YÎXú¾h‰Y‚r×ÓÂö'WGFöããÂöfö÷FW#ãÂ÷6V7F–öãàĞ¢ÂöF—càĞ¢ÂõG&ç6—F–öãàĞ Ğ¢ÅG&ç6—F–öâæÖSÒ&ÖöFÂ#àĞ¢ÆF—bbÖ–cÒ'fö–6Ræ7F—fRçfÇVR"6Æ73Ò'fö–6RÖ÷fW&Æ’#àĞ¢Ç6V7F–öâ6Æ73Ò'fö–6RÖF–Æör"&öÆSÒ&F–Æör"&–ÖÖöFÃÒ'G'VR"&–ÖÆ&VÃÒ.ŠúŞ™û>˜	®ŠùÒ#ãÆ†VFW#ãÆF—cãÄ–6öâæÖSÒ&Ö–2"§6—¦SÒ##""óãÆƒ#îŠúŞ™û>˜	®ŠùÓÂöƒ#ãÂöF—cãÇ7ããÆ“ãÂö“ç·²fö–6Rç7FGW4Æ&VÂçfÇVR×ÓÂ÷7ããÂö†VFW#ãÆF—b6Æ73Ò'fö–6R×W'6öâ#ãÆ"¦6Æ73Ò'²7V¶–æs¢fö–6Rç7FFRç7V¶–ærÒ#ç·²–æ—F–Ç2‡fö–6Rç7FFRçVW$æÖR’×ÓÂö#ãÆƒ3ç·²fö–6Rç7FFRçVW$æÖR×ÓÂöƒ3ãÇç·²fö–6Ræ6öææV7FVBçfÇVRòfö–6Rç7FFRæGW&F–öâ¢fö–6Rç7FGW4Æ&VÂçfÇVR×ÓÂ÷ãÂöF—cãÆF—b6Æ73Ò&FWf–6R×&÷r#ãÆÆ&VÃî›ªnXX¾š8ãÇ6VÆV7BbÖÖöFVÃÒ'fö–6Rç7FFRæÖ–7&÷†öæT”B"6†ævSÒ'fö–6Ræ6†ævTÖ–7&÷†öæR#ãÆ÷F–öâfÇVSÒ"#î{;¾{¹ş›¹ŠêN›ªnXX¾š8ãÂö÷F–öããÆ÷F–öâbÖf÷#Ò&FWf–6R–âfö–6RæÖ–7&÷†öæW2çfÇVR"¦¶W“Ò&FWf–6RæFWf–6T–B"§fÇVSÒ&FWf–6RæFWf–6T–B#ç·²FWf–6RæÆ&VÂÇÂ~›ªnXX¾š8îŠëîZHrr×ÓÂö÷F–öããÂ÷6VÆV7CãÂöÆ&VÃãÆÆ&VÃîhšÎZ;YšƒÇ6VÆV7BbÖÖöFVÃÒ'fö–6Rç7FFRç7V¶W$”B"6†ævSÒ'fö–6RæÇ•7V¶W"#ãÆ÷F–öâfÇVSÒ"#î{;¾{¹ş›¹ŠêNhšÎZ;YšƒÂö÷F–öããÆ÷F–öâbÖf÷#Ò&FWf–6R–âfö–6Rç7V¶W'2çfÇVR"¦¶W“Ò&FWf–6RæFWf–6T–B"§fÇVSÒ&FWf–6RæFWf–6T–B#ç·²FWf–6RæÆ&VÂÇÂ~hšÎZ;YšŠëîZHrr×ÓÂö÷F–öããÂ÷6VÆV7CãÂöÆ&VÃãÂöF—cãÆF—b6Æ73Ò'fö–6RÖ7F–öç2#ãÆ'WGFöâbÖ–cÒ'fö–6Ræ–æ6öÖ–ærçfÇVR"6Æ73Ò&66WBÖ6ÆÂ"F—FÆSÒ.hê^Y
Â"&–ÖÆ&VÃÒ.hê^Y
Â"6Æ–6³Ò'fö–6Ræ66WD6ÆÂ#ãÄ–6öâæÖSÒ'†öæR"§6—¦SÒ##2"óãÂö'WGFöããÆ'WGFöâbÖ–cÒ'fö–6Ræ–æ6öÖ–ærçfÇVR"6Æ73Ò&†æwW"F—FÆSÒ.h¹.{¹Ò"&–ÖÆ&VÃÒ.h¹.{¹Ò"6Æ–6³Ò'fö–6Rç&V¦V7D6ÆÂ#ãÄ–6öâæÖSÒ'†öæTöfb"§6—¦SÒ##2"óãÂö'WGFöããÇFV×ÆFRbÖVÇ6SãÆ'WGFöâ¦6Æ73Ò'²7F—fS¢fö–6Rç7FFRæ×WFVBÒ"§F—FÆSÒ'fö–6Rç7FFRæ×WFVBò~Xùnkh™Ù™û2r¢~™Ù™û2r"¦&–ÖÆ&VÃÒ'fö–6Rç7FFRæ×WFVBò~Xùnkh™Ù™û2r¢~™Ù™û2r"6Æ–6³Ò'fö–6RçFövvÆT×WFR#ãÄ–6öâ¦æÖSÒ'fö–6Rç7FFRæ×WFVBòvÖ–4öfbr¢vÖ–2r"§6—¦SÒ##""óãÂö'WGFöããÆ'WGFöâ6Æ73Ò&†æwW"F—FÆSÒ.hÈ.ijÒ"&–ÖÆ&VÃÒ.hÈ.ijÒ"6Æ–6³Ò'fö–6Ræ†æwW#ãÄ–6öâæÖSÒ'†öæTöfb"§6—¦SÒ##B"óãÂö'WGFöããÆ'WGFöâ¦6Æ73Ò'²7F—fS¢fö–6Rç7FFRç7V¶W$×WFVBÒ"§F—FÆSÒ'fö–6Rç7FFRç7V¶W$×WFVBò~h.ZHŞhšÎZ;Yš‚r¢~™Ù™û>hšÎZ;Yš‚r"¦&–ÖÆ&VÃÒ'fö–6Rç7FFRç7V¶W$×WFVBò~h.ZHŞhšÎZ;Yš‚r¢~™Ù™û>hšÎZ;Yš‚r"6Æ–6³Ò'fö–6RçFövvÆU7V¶W"#ãÄ–6öâæÖSÒ'föÇVÖR"§6—¦SÒ##""óãÂö'WGFöããÂ÷FV×ÆFSãÂöF—cãÆfö÷FW#ãÇ7ããÄ–6öâæÖSÒ'6†–VÆB"§6—¦SÒ#R"óâ›ªnXX¾š8îK¸^YÊiÊÎjÊ˜	®ŠùŞKŠŞKÛşyJƒÂ÷7ããÇ7G&öæsç·²fö–6Rç7FFRçVÆ—G’×ÓÂ÷7G&öæsãÂöfö÷FW#ãÆVF–ò§&VcÒ&&–æE&VÖ÷FTVF–ò"WF÷Æ“ãÂöVF–óãÂ÷6V7F–öãàĞ¢ÂöF—càĞ¢ÂõG&ç6—F–öãàĞ Ğ¢ÆF—bbÖ–cÒ'6†÷t7&VFR"6Æ73Ò&ÖöFÂÖ&6¶G&÷"6Æ–6²ç6VÆcÒ'6†÷t7&VFRÒfÇ6R#ãÆf÷&Ò6Æ73Ò&ÖöFÂ"&öÆSÒ&F–Æör"&–ÖÖöFÃÒ'G'VR"&–ÖÆ&VÆÆVF'“Ò&7&VFR×&ööÒ×F—FÆR"7V&Ö—Bç&WfVçCÒ&7&VFU&ööÒ#ãÆ'WGFöâG—SÒ&'WGFöâ"6Æ73Ò&ÖöFÂÖ6Æ÷6R"&–ÖÆ&VÃÒ.X[>™zÒ"6Æ–6³Ò'6†÷t7&VFRÒfÇ6R#ì9sÂö'WGFöããÇ7â6Æ73Ò&ÖöFÂÖ–6öâ#ãÄ–6öâæÖSÒ'ÇW2"§6—¦SÒ##R"óãÂ÷7ããÆƒ"–CÒ&7&VFR×&ööÒ×F—FÆR#îX‰¾[»®ikh‹ş™{CÂöƒ#ãÇîh‹ş™{NX‰¾[»®YîKÉ®yIşh‰‚KØŞ˜(Šû~z8#Â÷ãÆÆ&VÃîh‹ş™{NYŞz{Æ–çWBbÖÖöFVÃÒ'&ööÔæÖR"Ö†ÆVæwFƒÒ#C‚"WFöfö7W2Æ6V†öÆFW#Ò.Kè¾Zh.ûÉ®YiÊ¾ˆNiË¢#ãÂöÆ&VÃãÆ'WGFöâ6Æ73Ò&'WGFöâ&–Ö'’"¦F—6&ÆVCÒ&'W7’ÇÂ&ööÔæÖRçG&–Ò‚’#ç·²'W7’ò~jÚ>YÊX‰¾[»®(
br¢~X‰¾[»®h‹ş™{Br×ÓÂö'WGFöããÂöf÷&ÓãÂöF—càĞ¢ÆF—bbÖ–cÒ'6†÷t¦ö–â"6Æ73Ò&ÖöFÂÖ&6¶G&÷"6Æ–6²ç6VÆcÒ'6†÷t¦ö–âÒfÇ6R#ãÆf÷&Ò6Æ73Ò&ÖöFÂ"&öÆSÒ&F–Æör"&–ÖÖöFÃÒ'G'VR"&–ÖÆ&VÆÆVF'“Ò&¦ö–â×&ööÒ×F—FÆR"7V&Ö—Bç&WfVçCÒ&¦ö–å&ööÒ#ãÆ'WGFöâG—SÒ&'WGFöâ"6Æ73Ò&ÖöFÂÖ6Æ÷6R"&–ÖÆ&VÃÒ.X[>™zÒ"6Æ–6³Ò'6†÷t¦ö–âÒfÇ6R#ì9sÂö'WGFöããÇ7â6Æ73Ò&ÖöFÂÖ–6öâ#ãÄ–6öâæÖSÒ'&ööÒ"§6—¦SÒ##R"óãÂ÷7ããÆƒ"–CÒ&¦ö–â×&ööÒ×F—FÆR#îXªXZ^h‹ş™{CÂöƒ#ãÇî‹é>XZ^iÈ¾Xø¾XˆnKª¾y¨B‚KØŞ˜(Šû~z8#Â÷ãÆÆ&VÃî˜(Šû~zÆ–çWBbÖÖöFVÃÒ&–çf—FT6öFR"Ö†ÆVæwFƒÒ#‚"WFöfö7W2WFö6—FÆ—¦SÒ&6†&7FW'2"7VÆÆ6†V6³Ò&fÇ6R"Æ6V†öÆFW#Ò$$4C#3CR#ãÂöÆ&VÃãÆ'WGFöâ6Æ73Ò&'WGFöâ&–Ö'’"¦F—6&ÆVCÒ&'W7’ÇÂ–çf—FT6öFRçG&–Ò‚’æÆVæwF‚ÓÒ‚#ç·²'W7’ò~jÚ>YÊXªXZ^(
br¢~zîŠêNXªXZRr×ÓÂö'WGFöããÂöf÷&ÓãÂöF—càĞ¢ÆF—bbÖ–cÒ'6†÷t–çf—FR"6Æ73Ò&ÖöFÂÖ&6¶G&÷"6Æ–6²ç6VÆcÒ'6†÷t–çf—FRÒfÇ6R#ãÇ6V7F–öâ6Æ73Ò&ÖöFÂ"&öÆSÒ&F–Æör"&–ÖÖöFÃÒ'G'VR"&–ÖÆ&VÆÆVF'“Ò&–çf—FRÖg&–VæB×F—FÆR#ãÆ'WGFöâG—SÒ&'WGFöâ"6Æ73Ò&ÖöFÂÖ6Æ÷6R"&–ÖÆ&VÃÒ.X[>™zÒ"6Æ–6³Ò'6†÷t–çf—FRÒfÇ6R#ì9sÂö'WGFöããÇ7â6Æ73Ò&ÖöFÂÖ–6öâ#ãÄ–6öâæÖSÒ'W6W'2"§6—¦SÒ##R"óãÂ÷7ããÆƒ"–CÒ&–çf—FRÖg&–VæB×F—FÆR#î˜(Šû~Z[ŞXø³Âöƒ#ãÇîZ[ŞXø¾[ny»Nhê^XªXZ^(	Ç·²6VÆV7FVE&ööÓòææÖR×Ş(	Ş8#Â÷ãÆF—bbÖ–cÒ&–çf—FT6æF–FFW2æÆVæwF‚"6Æ73Ò&–çf—FRÖÆ—7B#ãÆ'WGFöâbÖf÷#Ò&g&–VæB–â–çf—FT6æF–FFW2"¦¶W“Ò&g&–VæBæ–B"¦F—6&ÆVCÒ&'W7’"6Æ–6³Ò&–çf—FTg&–VæB†g&–VæBæ–B’#ãÆ#ç·²–æ—F–Ç2†g&–VæBæF—7Æ•öæÖR’×ÓÂö#ãÇ7ããÇ7G&öæsç·²g&–VæBæF—7Æ•öæÖR×ÓÂ÷7G&öæsãÇ6ÖÆÃç·²g&–VæBæöæÆ–æRò~YÊ{«òr¢~zk¾{«òr×ÓÂ÷6ÖÆÃãÂ÷7ããÆVÓî˜(ŠûsÂöVÓãÂö'WGFöããÂöF—cãÆF—bbÖVÇ6R6Æ73Ò'6ÖÆÂÖV×G’#îk*iÈXúş˜(Šû~y¨NZ[ŞXø³ÂöF—cãÂ÷6V7F–öããÂöF—càĞ Ğ¢ÅG&ç6—F–öâæÖSÒ'Fö7B#ãÆF—bbÖ–cÒ'Fö7DÖW76vR"6Æ73Ò'Fö7B"¦6Æ73Ò'²W'&÷#¢Fö7DW'&÷"Ò"§&öÆSÒ'Fö7DW'&÷"òvÆW'Br¢w7FGW2r"&–ÖÆ—fSÒ'öÆ—FR#ãÄ–6öâ¦æÖSÒ'Fö7DW'&÷"òvÆW'Br¢v6†V6²r"§6—¦SÒ#r"óãÇ7ãç·²Fö7DÖW76vR×ÓÂ÷7ããÂöF—cãÂõG&ç6—F–öãàĞ¢ÂöF—càĞ£Â÷FV×ÆFSàĞ