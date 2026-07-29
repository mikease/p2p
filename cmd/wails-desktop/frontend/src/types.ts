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
  path: 'p2p' | 'udp_relay' | 'wss_relay' | 'offline'
  online: boolean
}

export interface NetworkState {
  status: 'stopped' | 'starting' | 'connected' | 'transport_only' | 'stopping' | 'error'
  room_id?: string
  room_name?: string
  virtual_ip?: string
  direct_peers: number
  direct_endpoints?: Record<string, string>
  relay_available: boolean
  udp_relay_ready: boolean
  wss_relay_ready: boolean
  minecraft_lan_ready: boolean
  network_policy?: 'all' | 'social' | 'account'
  peers: NetworkPeer[]
  last_error?: string
  logs: string[]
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
