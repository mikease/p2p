export type Page = 'home' | 'friends' | 'chat' | 'links' | 'settings'

export interface UserView {
  id: string
  username: string
  display_name: string
  online: boolean
}

export interface FriendRequestView {
  id: string
  user: UserView
}

export interface RoomMemberView {
  user: UserView
  role: string
  device_id: string
}

export interface RoomView {
  id: string
  name: string
  owner_id: string
  invite_code: string
  members: RoomMemberView[]
  unread_count: number
}

export interface Snapshot {
  me: UserView
  friends: UserView[]
  incoming: FriendRequestView[]
  outgoing: FriendRequestView[]
  rooms: RoomView[]
}

export interface NetworkPeer {
  node_id: string
  name: string
  virtual_ip: string
  path: 'p2p' | 'udp_relay' | 'quic_relay' | 'wss_relay' | 'offline'
  online: boolean
}

export interface NetworkState {
  status: 'stopped' | 'starting' | 'connected' | 'transport_only' | 'stopping' | 'repairing' | 'error'
  room_id?: string
  room_name?: string
  virtual_ip?: string
  direct_peers: number
  direct_endpoints?: Record<string, string>
  relay_available: boolean
  udp_relay_ready: boolean
  quic_relay_ready: boolean
  wss_relay_ready: boolean
  selected_relay?: string
  relay_paths?: RelayPathStatus[]
  ice_paths?: ICEPathStatus[]
  port_mapping?: PortMappingStatus
  minecraft_lan_ready: boolean
  game_profiles?: GameProfileStatus[]
  network_policy?: 'all' | 'social' | 'account'
  peers: NetworkPeer[]
  last_error?: string
  logs: string[]
}

export interface GameProfileStatus {
  id: string
  name: string
  description: string
  ready: boolean
  routes?: string[]
  ports?: Array<{ protocol: string; from: number; to: number; purpose: string }>
}

export interface ICEPathStatus {
  peer_id: string
  state: string
  local_candidate?: string
  remote_candidate?: string
  controlling: boolean
  error?: string
}

export interface PortMappingStatus {
  enabled: boolean
  supported: boolean
  protocols?: string[]
  method?: string
  external?: string
  good_until?: string
  last_probe?: string
  error?: string
}

export interface RelayPathStatus {
  id: string
  region?: string
  transport: 'udp' | 'quic' | 'wss'
  address: string
  available: boolean
  rtt_ms: number
  jitter_ms: number
  loss: number
  score: number
  selected: boolean
}

export interface WintunRepairResult {
  adapter_name: string
  adapter_guid: string
  interface_index: number
  driver_version: string
  removed_ipv4: number
  stable_identity: boolean
  restarted: boolean
}

export interface PublicConfig {
  coordinator_url: string
  stun: string
  relay: string
  username: string
  display_name: string
  tun_name: string
}

export interface BootstrapState {
  setup_required: boolean
  config: PublicConfig
  snapshot?: Snapshot
  devices?: DeviceView[]
  network: NetworkState
  firewall?: FirewallReport
  update?: UpdateStatus
  error?: string
}

export interface UpdateStatus {
  enabled: boolean
  current_version: string
  available: boolean
  available_version?: string
  downloaded: boolean
  installer_path?: string
  checked_at?: string
  error?: string
}

export interface FirewallReport {
  supported: boolean
  firewall_enabled: boolean
  rule_present: boolean
  needs_repair: boolean
  program?: string
  rule_name?: string
  error?: string
}

export interface DeviceView {
  id: string
  public_key: string
  created_at: string
  current: boolean
}

export interface PreflightState {
  runtime_ready: boolean
  administrator: boolean
  client_ready: boolean
  wintun_ready: boolean
  message: string
}

export interface CoordinatorCheck {
  reachable: boolean
  message: string
}

export interface ChatMessage {
  id: string
  room_id: string
  sender: UserView
  client_id: string
  text: string
  sequence: number
  created_at: string
  decryption_failed?: boolean
  pending?: boolean
  failed?: boolean
}

export interface ChatHistory {
  messages: ChatMessage[]
  latest_sequence: number
  unread_count: number
}

export interface FileTransfer {
  id: string
  room_id: string
  sender_id: string
  recipient_id: string
  file_name: string
  size: number
  status: string
  transport_path?: string
  local?: {
    status: string
    transferred_bytes: number
    speed_bytes_per_second: number
    eta_seconds: number
    error?: string
  }
}

export interface VoiceSignal {
  id: string
  room_id: string
  recipient_id: string
  recipient_device_id: string
  sender_device_id: string
  call_id: string
  kind: 'invite' | 'accept' | 'reject' | 'busy' | 'hangup'
  sender: UserView
  payload: {
    description?: RTCSessionDescriptionInit
    reason?: string
    participants?: VoiceParticipant[]
    group?: boolean
    mesh?: boolean
  }
}

export interface VoiceParticipant {
  id: string
  display_name: string
}

export interface BackendEvent {
  id: string
  type: string
  room_id?: string
  voice?: VoiceSignal
  transfer?: FileTransfer
}
