import { Status } from '../../wailsjs/go/main/App'
import { Bootstrap, CheckCoordinator, Logout, Preflight, Setup } from '../../wailsjs/go/main/SettingsService'
import { Accept as AcceptFriend, Request as RequestFriend, Search as SearchFriends } from '../../wailsjs/go/main/PeerService'
import { Create, Invite, Join, MarkRead, Messages, RemoveMember, SendMessage } from '../../wailsjs/go/main/RoomService'
import { Connect, Disconnect } from '../../wailsjs/go/main/TunnelService'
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
import type { BootstrapState, ChatHistory, CoordinatorCheck, FileTransfer, PreflightState } from '../types'

const decode = <T>(payload: string): T => JSON.parse(payload) as T
const encode = (payload: unknown): string => JSON.stringify(payload)

export const backend = {
  status: () => Status(),
  bootstrap: async () => decode<BootstrapState>(await Bootstrap()),
  preflight: async () => decode<PreflightState>(await Preflight()),
  checkCoordinator: async (url: string) => decode<CoordinatorCheck>(await CheckCoordinator(url)),
  setup: async (payload: unknown) => decode<BootstrapState>(await Setup(encode(payload))),
  logout: async () => decode(await Logout()),
  createRoom: async (name: string) => decode<any>(await Create(encode({ name }))),
  joinRoom: async (inviteCode: string) => decode<any>(await Join(encode({ invite_code: inviteCode }))),
  requestFriend: async (username: string) => decode<any>(await RequestFriend(encode({ username }))),
  acceptFriend: async (requestId: string) => decode<any>(await AcceptFriend(encode({ request_id: requestId }))),
  searchFriends: async (query: string) => decode<any>(await SearchFriends(query)),
  inviteFriend: async (roomId: string, userId: string) => decode<any>(await Invite(encode({ room_id: roomId, user_id: userId }))),
  removeMember: async (roomId: string, userId: string) => decode<any>(await RemoveMember(encode({ room_id: roomId, user_id: userId }))),
  connect: async (roomId: string) => decode<any>(await Connect(encode({ room_id: roomId }))),
  disconnect: async () => decode<any>(await Disconnect()),
  signalVoice: async (payload: unknown) => decode<any>(await SignalVoice(encode(payload))),
  messages: async (roomId: string, since = 0) => decode<ChatHistory>(await Messages(roomId, since)),
  sendMessage: async (roomId: string, text: string) => decode<any>(await SendMessage(encode({ room_id: roomId, text, client_id: crypto.randomUUID() }))),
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
