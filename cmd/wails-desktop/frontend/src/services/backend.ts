import { Exit, SetCloseBehavior, Status } from '../../wailsjs/go/main/App'
import { Bootstrap, CheckCoordinator, CheckUpdate, Firewall, InstallUpdate, Logout, Preflight, RemoveDevice, RepairFirewall, ResetPassword, Setup, Update } from '../../wailsjs/go/main/SettingsService'
import { Accept as AcceptFriend, Remove as RemoveFriend, RemoveRequest, Request as RequestFriend, Search as SearchFriends } from '../../wailsjs/go/main/PeerService'
import { Create, Invite, Join, Leave, MarkRead, Messages, RemoveMember, SendMessage } from '../../wailsjs/go/main/RoomService'
import { Connect, Disconnect, Repair } from '../../wailsjs/go/main/TunnelService'
import { Signal as SignalVoice } from '../../wailsjs/go/main/VoiceService'
import {
  Accept as AcceptFile,
  Cancel as CancelFile,
  List as ListFiles,
  Pause as PauseFile,
  Pick,
  Propose,
  Reject as RejectFile,
  Resume as ResumeFile,
} from '../../wailsjs/go/main/FileTransferService'
import type { BootstrapState, ChatHistory, CoordinatorCheck, FileTransfer, FirewallReport, PreflightState, UpdateStatus, WintunRepairResult } from '../types'

const decode = <T>(payload: string): T => JSON.parse(payload) as T
const encode = (payload: unknown): string => JSON.stringify(payload)

const realBackend = {
  status: () => Status(),
  setCloseBehavior: (behavior: 'background' | 'exit') => SetCloseBehavior(behavior),
  bootstrap: async () => decode<BootstrapState>(await Bootstrap()),
  preflight: async () => decode<PreflightState>(await Preflight()),
  checkCoordinator: async (url: string) => decode<CoordinatorCheck>(await CheckCoordinator(url)),
  setup: async (payload: unknown) => { decode(await Setup(encode(payload))) },
  resetPassword: async (username: string, newPassword: string) => decode(await ResetPassword(encode({ username, new_password: newPassword }))),
  logout: async () => decode(await Logout()),
  removeDevice: async (deviceId: string) => decode(await RemoveDevice(encode({ device_id: deviceId }))),
  firewall: async () => decode<FirewallReport>(await Firewall()),
  repairFirewall: async () => decode<FirewallReport>(await RepairFirewall()),
  update: async () => decode<UpdateStatus>(await Update()),
  checkUpdate: async () => decode<UpdateStatus>(await CheckUpdate()),
  installUpdate: async () => decode<any>(await InstallUpdate()),
  exit: () => Exit(),
  createRoom: async (name: string) => decode<any>(await Create(encode({ name }))),
  joinRoom: async (inviteCode: string) => decode<any>(await Join(encode({ invite_code: inviteCode }))),
  requestFriend: async (username: string) => decode<any>(await RequestFriend(encode({ username }))),
  acceptFriend: async (requestId: string) => decode<any>(await AcceptFriend(encode({ request_id: requestId }))),
  removeFriend: async (userId: string) => decode<any>(await RemoveFriend(encode({ user_id: userId }))),
  removeFriendRequest: async (requestId: string) => decode<any>(await RemoveRequest(encode({ request_id: requestId }))),
  searchFriends: async (query: string) => decode<any>(await SearchFriends(query)),
  inviteFriend: async (roomId: string, userId: string) => decode<any>(await Invite(encode({ room_id: roomId, user_id: userId }))),
  removeMember: async (roomId: string, userId: string) => decode<any>(await RemoveMember(encode({ room_id: roomId, user_id: userId }))),
  leaveRoom: async (roomId: string) => decode<any>(await Leave(encode({ room_id: roomId }))),
  connect: async (roomId: string) => decode<any>(await Connect(encode({ room_id: roomId }))),
  disconnect: async () => decode<any>(await Disconnect()),
  repairTunnel: async () => decode<WintunRepairResult>(await Repair()),
  signalVoice: async (payload: unknown) => decode<any>(await SignalVoice(encode(payload))),
  messages: async (roomId: string, since = 0) => decode<ChatHistory>(await Messages(roomId, since)),
  sendMessage: async (roomId: string, text: string, clientId: string = crypto.randomUUID()) => decode<any>(await SendMessage(encode({ room_id: roomId, text, client_id: clientId }))),
  markRead: async (roomId: string, sequence: number) => decode<any>(await MarkRead(encode({ room_id: roomId, sequence }))),
  listFiles: async (roomId: string) => decode<{ transfers: FileTransfer[] }>(await ListFiles(roomId)),
  pickFile: async () => decode<any>(await Pick('{}')),
  proposeFile: async (roomId: string, recipientId: string, selectionId: string) => decode<any>(await Propose(encode({ room_id: roomId, recipient_id: recipientId, selection_id: selectionId }))),
  fileAction: async (action: string, transferId: string) => {
    const payload = encode({ transfer_id: transferId })
    const calls: Record<string, (payload: string) => Promise<string>> = {
      accept: AcceptFile, reject: RejectFile, pause: PauseFile, resume: ResumeFile, cancel: CancelFile,
    }
    if (!calls[action]) throw new Error('未知文件操作')
    return decode<any>(await calls[action](payload))
  },
}

export const visualPreview = import.meta.env.DEV && new URLSearchParams(window.location.search).get('preview') === '1'
const previewParams = new URLSearchParams(window.location.search)
const previewNetworkMode = previewParams.get('network')
const previewStartupMode = previewParams.get('startup')
const previewSetupAuth = previewParams.get('setupAuth')
let previewStatusChecks = 0

const previewState: BootstrapState = {
  setup_required: false,
  config: {
    coordinator_url: 'https://shuan.space',
    stun: 'node.shuan.space:3478,stun.l.google.com:19302,global.stun.twilio.com:3478',
    relay: 'udp://node.shuan.space:3479?id=server-103-udp&region=primary,quic://node.shuan.space:3480?id=server-103-quic&region=primary,wss://shuan.space/v1/relay?id=server-103-wss&region=primary',
    username: 'player_one',
    display_name: 'player_one',
    tun_name: 'VirtualLAN',
  },
  snapshot: {
    me: { id: 'me', username: 'player_one', display_name: 'player_one', online: true },
    friends: [
      { id: 'friend-1', username: 'cloud_striker', display_name: 'CloudStriker', online: true },
      { id: 'friend-2', username: 'neon_shadow', display_name: 'NeonShadow', online: true },
      { id: 'friend-3', username: 'silent_slayer', display_name: 'SilentSlayer', online: false },
    ],
    incoming: [{ id: 'request-1', user: { id: 'friend-4', username: 'void_walker', display_name: 'VoidWalker', online: true } }],
    outgoing: [],
    rooms: [{
      id: 'room-1', name: '周末生存联机', owner_id: 'me', invite_code: 'VL8K2M7Q', unread_count: 2,
      members: [
        { user: { id: 'me', username: 'player_one', display_name: 'player_one', online: true }, role: 'owner', device_id: 'node-me' },
        { user: { id: 'friend-1', username: 'cloud_striker', display_name: 'CloudStriker', online: true }, role: 'member', device_id: 'node-1' },
        { user: { id: 'friend-2', username: 'neon_shadow', display_name: 'NeonShadow', online: true }, role: 'member', device_id: 'node-2' },
        { user: { id: 'friend-3', username: 'silent_slayer', display_name: 'SilentSlayer', online: false }, role: 'member', device_id: 'node-3' },
      ],
    }],
  },
  network: {
    status: 'connected', room_id: 'mesh-global', room_name: '全局虚拟网络', virtual_ip: '10.231.0.1',
      direct_peers: 1, direct_endpoints: { 'node-1': '203.0.113.20:4567' }, relay_available: true, udp_relay_ready: true, quic_relay_ready: true, wss_relay_ready: true, selected_relay: 'cn-east-quic', minecraft_lan_ready: true, network_policy: 'social', game_profiles: [
        { id: 'minecraft-java', name: 'Minecraft Java', description: '组播发现与动态 TCP 游戏端口', ready: true, routes: ['224.0.2.60/32'], ports: [{ protocol: 'udp', from: 4445, to: 4445, purpose: 'LAN 组播发现' }] },
        { id: 'minecraft-bedrock', name: 'Minecraft Bedrock', description: '广播发现与默认游戏端口', ready: true, routes: ['255.255.255.255/32'], ports: [{ protocol: 'udp', from: 19132, to: 19133, purpose: '游戏与 LAN 发现' }] },
      ],
      relay_paths: [
        { id: 'cn-east-quic', region: '华东', transport: 'quic', address: 'relay.example.test:3480', available: true, rtt_ms: 28, jitter_ms: 3, loss: 0, score: 39, selected: true },
        { id: 'cn-east-udp', region: '华东', transport: 'udp', address: 'relay.example.test:3479', available: true, rtt_ms: 42, jitter_ms: 5, loss: 0.01, score: 57, selected: false },
        { id: 'cn-east-wss', region: '华东', transport: 'wss', address: 'wss://relay.example.test/v1/relay', available: true, rtt_ms: 55, jitter_ms: 8, loss: 0, score: 106, selected: false },
      ],
    peers: [
      { node_id: 'node-1', name: 'CloudStriker', virtual_ip: '10.231.0.2', path: 'p2p', online: true },
      { node_id: 'node-2', name: 'NeonShadow', virtual_ip: '10.231.0.3', path: 'udp_relay', online: true },
      { node_id: 'node-3', name: 'SilentSlayer', virtual_ip: '10.231.0.4', path: 'offline', online: false },
      { node_id: 'node-4', name: 'VoidWalker', virtual_ip: '10.231.0.5', path: 'wss_relay', online: true },
    ],
    logs: ['网络核心已启动', 'P2P 直连已建立：CloudStriker', 'Relay 服务器已确认可达'],
  },
  firewall: { supported: true, firewall_enabled: true, rule_present: true, needs_repair: false, rule_name: 'Virtual LAN Encrypted Network', program: 'C:\\Program Files\\Virtual LAN\\client.exe' },
  update: { enabled: true, current_version: '1.2.0', available: false, downloaded: false, checked_at: new Date().toISOString() },
}

function createPreviewState() {
  const next = structuredClone(previewState)
  if (previewNetworkMode === 'transport') {
    next.network.status = 'transport_only'
    next.network.virtual_ip = ''
    next.network.logs = ['P2P 打洞成功：203.0.113.20:4567', '虚拟网卡启动失败：测试预览']
  }
  return next
}

const previewMessages: ChatHistory = {
  latest_sequence: 3, unread_count: 0,
  messages: [
    { id: 'm1', room_id: 'room-1', sender: previewState.snapshot!.friends[0], client_id: 'c1', text: '今晚八点开服，大家直接进房间。', sequence: 1, created_at: new Date(Date.now() - 120000).toISOString() },
    { id: 'm2', room_id: 'room-1', sender: previewState.snapshot!.me, client_id: 'c2', text: '收到，我已经连上虚拟局域网了。', sequence: 2, created_at: new Date(Date.now() - 60000).toISOString() },
    { id: 'm3', room_id: 'room-1', sender: previewState.snapshot!.friends[1], client_id: 'c3', text: '我这里走加密中继，延迟也正常。', sequence: 3, created_at: new Date().toISOString() },
  ],
}

const previewTransfers: FileTransfer[] = [
  { id: 'f1', room_id: 'room-1', sender_id: 'me', recipient_id: 'friend-1', file_name: 'modpack-v2.zip', size: 734003200, status: 'transferring', transport_path: 'direct', local: { status: 'transferring', transferred_bytes: 469762048, speed_bytes_per_second: 12582912, eta_seconds: 21 } },
  { id: 'f2', room_id: 'room-1', sender_id: 'friend-2', recipient_id: 'me', file_name: 'server-config.zip', size: 18874368, status: 'proposed', transport_path: 'relay' },
  { id: 'f3', room_id: 'room-1', sender_id: 'me', recipient_id: 'friend-2', file_name: 'readme.pdf', size: 2516582, status: 'completed', transport_path: 'relay', local: { status: 'completed', transferred_bytes: 2516582, speed_bytes_per_second: 0, eta_seconds: 0 } },
]

const previewBackend = {
  status: async () => {
    previewStatusChecks++
    return {
      ready: previewStartupMode !== 'slow' || previewStatusChecks >= 30,
      error: previewStartupMode === 'error' ? '测试：本地联机核心启动失败' : undefined,
      close_behavior: 'background',
      version: '1.2.0',
    }
  },
  bootstrap: async () => createPreviewState(),
  preflight: async () => ({ runtime_ready: true, administrator: true, client_ready: true, wintun_ready: true, message: '应用联机核心与 Wintun 已就绪；退出应用会同步断开虚拟网络' }),
  checkCoordinator: async () => ({ reachable: true, message: '协调服务连接正常' }),
  setup: async () => {
    if (previewSetupAuth === 'fail') throw new Error('服务器返回 401 Unauthorized: unauthorized')
  },
  resetPassword: async () => ({ reset: true }),
  setCloseBehavior: async () => undefined,
  logout: async () => ({}),
  createRoom: async () => previewState.snapshot!.rooms[0], joinRoom: async () => previewState.snapshot!.rooms[0],
  requestFriend: async () => ({}), acceptFriend: async () => ({}), removeFriend: async () => ({}), removeFriendRequest: async () => ({}),
  searchFriends: async () => ({ users: previewState.snapshot!.friends }),
  inviteFriend: async () => ({}), removeMember: async () => ({}), leaveRoom: async () => ({}), connect: async () => ({}), disconnect: async () => ({}),
  repairTunnel: async () => ({ adapter_name: 'VirtualLAN', adapter_guid: '{6F0D7D03-CDBF-4F50-B5DF-DFC39E4D2FA3}', interface_index: 69, driver_version: '0.14', removed_ipv4: 1, stable_identity: true, restarted: true }),
  firewall: async () => structuredClone(previewState.firewall!),
  repairFirewall: async () => ({ ...structuredClone(previewState.firewall!), rule_present: true, needs_repair: false }),
  update: async () => structuredClone(previewState.update!), checkUpdate: async () => structuredClone(previewState.update!), installUpdate: async () => ({ launched: true }), exit: async () => undefined,
  signalVoice: async () => ({}),
  messages: async () => structuredClone(previewMessages), sendMessage: async () => ({}), markRead: async () => ({}),
  listFiles: async () => ({ transfers: structuredClone(previewTransfers) }),
  pickFile: async () => ({ file_name: 'preview.zip', size: 1024, selection_id: 'preview' }), proposeFile: async () => ({}), fileAction: async () => ({}), removeDevice: async () => ({}),
}

export const backend = visualPreview ? previewBackend : realBackend
