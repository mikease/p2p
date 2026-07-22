<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { EventsOn, WindowHide, WindowMinimise, WindowToggleMaximise } from '../wailsjs/runtime/runtime'
import { backend } from './services/backend'
import type { BootstrapState, ChatMessage, CoordinatorCheck, FileTransfer, Page, PreflightState, RoomView } from './types'

const nav: { page: Page; label: string; icon: string }[] = [
  { page: 'home', label: '首页', icon: '⌂' }, { page: 'room', label: '房间', icon: '⌁' },
  { page: 'friends', label: '好友', icon: '♙' }, { page: 'chat', label: '聊天', icon: '◌' },
  { page: 'files', label: '文件', icon: '⇅' }, { page: 'settings', label: '设置与诊断', icon: '⚙' },
]

const state = ref<BootstrapState | null>(null)
const preflight = ref<PreflightState | null>(null)
const activePage = ref<Page>((localStorage.getItem('activePage') as Page) || 'home')
const selectedRoomId = ref(localStorage.getItem('selectedRoomId') || '')
const loading = ref(true)
const busy = ref(false)
const serviceError = ref('')
const toastMessage = ref('')
const dark = ref(localStorage.getItem('theme') !== 'light')
const showCreate = ref(false)
const showJoin = ref(false)
const showFriend = ref(false)
const roomName = ref('')
const inviteCode = ref('')
const friendUsername = ref('')
const chatText = ref('')
const messages = ref<ChatMessage[]>([])
const transfers = ref<FileTransfer[]>([])
const fileRecipient = ref('')
const setupStep = ref(1)
const serverCheck = ref<CoordinatorCheck | null>(null)
const checkingServer = ref(false)
const setup = reactive({ coordinator_url: 'http://127.0.0.1:8080', deployment_token: '', username: '', stun: '127.0.0.1:3478', relay: '127.0.0.1:3479', tun_name: 'VirtualLAN' })
let refreshTimer = 0
let toastTimer = 0
let unlisten: (() => void) | undefined

const snapshot = computed(() => state.value?.snapshot)
const network = computed(() => state.value?.network)
const rooms = computed(() => snapshot.value?.rooms || [])
const selectedRoom = computed<RoomView | undefined>(() => rooms.value.find(room => room.id === selectedRoomId.value) || rooms.value[0])
const onlineFriends = computed(() => (snapshot.value?.friends || []).filter(friend => friend.online))
const networkConnected = computed(() => network.value?.status === 'connected')
const networkLabel = computed(() => networkConnected.value ? `已连接 · ${network.value?.virtual_ip || '分配地址中'}` : network.value?.status === 'starting' ? '正在连接好友' : network.value?.status === 'error' ? '连接异常' : '等待联机')
const pageTitle = computed(() => ({ home: '联机大厅', room: '房间', friends: '好友', chat: '聊天', files: '文件', settings: '设置与诊断' })[activePage.value])
const pageSubtitle = computed(() => ({ home: '和朋友快速进入同一个局域网', room: '成员、连接路径和房间功能', friends: '找到朋友并邀请加入当前房间', chat: '端到端加密房间消息', files: '需双方确认的 P2P 文件传输', settings: '服务器、权限和连接诊断' })[activePage.value])

function notify(message: string) {
  toastMessage.value = message
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => toastMessage.value = '', 3200)
}

function choosePage(page: Page) {
  activePage.value = page
  localStorage.setItem('activePage', page)
  if (page === 'chat') void loadMessages()
  if (page === 'files') void loadFiles()
}

function chooseRoom(id: string) {
  selectedRoomId.value = id
  localStorage.setItem('selectedRoomId', id)
  void loadMessages()
  void loadFiles()
}

async function refresh(silent = true) {
  try {
    state.value = await backend.bootstrap()
    serviceError.value = state.value.error || ''
    if (!selectedRoomId.value || !rooms.value.some(room => room.id === selectedRoomId.value)) {
      selectedRoomId.value = state.value.network.room_id || rooms.value[0]?.id || ''
    }
  } catch (error) {
    serviceError.value = String(error)
    if (!silent) notify(serviceError.value)
  } finally {
    loading.value = false
  }
}

async function createRoom() {
  if (!roomName.value.trim()) return
  busy.value = true
  try {
    const room = await backend.createRoom(roomName.value.trim())
    selectedRoomId.value = room.id
    showCreate.value = false
    roomName.value = ''
    choosePage('room')
    await refresh()
    notify('房间创建成功，可以邀请朋友了')
  } catch (error) { notify(String(error)) } finally { busy.value = false }
}

async function joinRoom() {
  if (!inviteCode.value.trim()) return
  busy.value = true
  try {
    const room = await backend.joinRoom(inviteCode.value.trim().toUpperCase())
    selectedRoomId.value = room.id
    showJoin.value = false
    inviteCode.value = ''
    choosePage('room')
    await refresh()
    notify('已加入房间')
  } catch (error) { notify(String(error)) } finally { busy.value = false }
}

async function addFriend() {
  if (!friendUsername.value.trim()) return
  busy.value = true
  try {
    await backend.requestFriend(friendUsername.value.trim())
    friendUsername.value = ''
    showFriend.value = false
    await refresh()
    notify('好友申请已发送')
  } catch (error) { notify(String(error)) } finally { busy.value = false }
}

async function acceptFriend(id: string) {
  try { await backend.acceptFriend(id); await refresh(); notify('已添加好友') } catch (error) { notify(String(error)) }
}

async function toggleTunnel() {
  if (!selectedRoom.value) return
  busy.value = true
  try {
    if (network.value?.status === 'connected' || network.value?.status === 'starting') await backend.disconnect()
    else await backend.connect(selectedRoom.value.id)
    await refresh(false)
  } catch (error) { notify(String(error)) } finally { busy.value = false }
}

async function loadMessages() {
  if (!selectedRoom.value) { messages.value = []; return }
  try {
    const history = await backend.messages(selectedRoom.value.id)
    messages.value = history.messages || []
    if (history.latest_sequence) await backend.markRead(selectedRoom.value.id, history.latest_sequence)
  } catch (error) { serviceError.value = String(error) }
}

async function sendChat() {
  const text = chatText.value.trim()
  if (!selectedRoom.value || !text) return
  chatText.value = ''
  try { await backend.sendMessage(selectedRoom.value.id, text); await loadMessages() } catch (error) { chatText.value = text; notify(String(error)) }
}

async function loadFiles() {
  if (!selectedRoom.value) { transfers.value = []; return }
  try { transfers.value = (await backend.listFiles(selectedRoom.value.id)).transfers || [] } catch (error) { serviceError.value = String(error) }
}

async function sendFile() {
  if (!selectedRoom.value || !fileRecipient.value || !networkConnected.value) return
  try {
    const picked = await backend.pickFile()
    if (!confirm(`发送“${picked.file_name}”（${formatBytes(picked.size)}）？\n\n对方仍需主动接受并选择保存位置。`)) return
    await backend.proposeFile(selectedRoom.value.id, fileRecipient.value, picked.selection_id)
    await loadFiles()
    notify('文件邀请已发送')
  } catch (error) { notify(String(error)) }
}

async function fileAction(action: string, id: string) {
  try { await backend.fileAction(action, id); await loadFiles() } catch (error) { notify(String(error)) }
}

async function completeSetup() {
  busy.value = true
  serviceError.value = ''
  try {
    await backend.setup({ ...setup, display_name: setup.username.trim() })
    await refresh(false)
    notify('欢迎进入联机大厅')
  } catch (error) {
    serviceError.value = friendlySetupError(error)
    notify(serviceError.value)
  } finally { busy.value = false }
}

async function advanceSetup() {
  if (setupStep.value !== 1) { setupStep.value++; return }
  checkingServer.value = true
  serviceError.value = ''
  try {
    serverCheck.value = await backend.checkCoordinator(setup.coordinator_url.trim())
    if (!serverCheck.value.reachable) {
      serviceError.value = serverCheck.value.message
      notify(serverCheck.value.message)
      return
    }
    setupStep.value++
  } catch (error) {
    serviceError.value = friendlySetupError(error)
    notify(serviceError.value)
  } finally { checkingServer.value = false }
}

function friendlySetupError(error: unknown) {
  const message = String(error).replace(/^Error:\s*/, '')
  if (/actively refused|connectex|无法连接协调服务器/i.test(message)) {
    return '无法连接协调服务器。使用 127.0.0.1 时请先启动 coordinator.exe；跨设备联机请输入已部署的服务器地址。'
  }
  return message
}

async function reconfigure() {
  await backend.logout()
  setupStep.value = 1
  await refresh()
}

function toggleTheme() {
  dark.value = !dark.value
  localStorage.setItem('theme', dark.value ? 'dark' : 'light')
}

function copyInvite() {
  if (selectedRoom.value) void navigator.clipboard.writeText(selectedRoom.value.invite_code).then(() => notify('邀请码已复制'))
}

function memberPath(deviceId: string) {
  const peer = network.value?.peers?.find(item => item.node_id === deviceId)
  if (!peer) return { label: networkConnected.value ? '等待路径' : '未连接', tone: 'idle', ip: '等待分配' }
  return { label: peer.path === 'direct' ? 'P2P 直连' : peer.path === 'relay' ? '加密中继' : '无可用路径', tone: peer.path, ip: peer.virtual_ip || '等待分配' }
}

function initials(name = '') { return name.trim().slice(0, 1).toUpperCase() || 'V' }
function formatTime(value: string) { return new Date(value).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) }
function formatBytes(value = 0) { if (!value) return '0 B'; const units = ['B', 'KB', 'MB', 'GB']; const index = Math.min(Math.floor(Math.log(value) / Math.log(1024)), 3); return `${(value / 1024 ** index).toFixed(index ? 1 : 0)} ${units[index]}` }
function fileProgress(item: FileTransfer) { return item.size ? Math.min(100, Math.round(((item.local?.transferred_bytes || 0) / item.size) * 100)) : 0 }

watch(selectedRoom, room => { if (room) fileRecipient.value = room.members.find(member => member.user.id !== snapshot.value?.me.id)?.user.id || '' })
watch(() => setup.coordinator_url, () => { serverCheck.value = null; serviceError.value = '' })
watch(dark, value => document.documentElement.dataset.theme = value ? 'dark' : 'light', { immediate: true })

onMounted(async () => {
  try {
    const status = await backend.status()
    if (!status.ready) serviceError.value = status.error || 'Go 桌面服务未就绪'
    await refresh(false)
    preflight.value = await backend.preflight()
  } catch (error) { serviceError.value = String(error); loading.value = false }
  refreshTimer = window.setInterval(() => { void refresh(); if (activePage.value === 'chat') void loadMessages(); if (activePage.value === 'files') void loadFiles() }, 2200)
  unlisten = EventsOn('backend:event', () => { void refresh(); if (activePage.value === 'chat') void loadMessages(); if (activePage.value === 'files') void loadFiles() })
})

onBeforeUnmount(() => { window.clearInterval(refreshTimer); window.clearTimeout(toastTimer); unlisten?.() })
</script>

<template>
  <div class="app-shell">
    <header class="titlebar">
      <div class="titlebar-drag"><span class="brand-mark">✣</span><strong>Virtual LAN</strong><small>联机大厅</small></div>
      <div class="window-actions"><button title="切换主题" @click="toggleTheme">{{ dark ? '☼' : '◐' }}</button><button title="最小化" @click="WindowMinimise">—</button><button title="最大化" @click="WindowToggleMaximise">□</button><button class="close" title="最小化到托盘" @click="WindowHide">×</button></div>
    </header>

    <div v-if="loading" class="loading-screen"><span class="loader"></span><strong>正在启动 Go 联机核心</strong><small>准备房间、好友与网络状态…</small></div>

    <main v-else-if="state?.setup_required" class="setup-screen">
      <section class="setup-card">
        <aside><div class="setup-brand"><span class="brand-mark">✣</span><strong>Virtual LAN</strong></div><h2>四步进入联机大厅</h2><button v-for="step in 4" :key="step" :class="{ active: setupStep === step, done: setupStep > step }"><b>{{ step }}</b><span>{{ ['连接服务','创建身份','环境检测','进入大厅'][step - 1] }}</span></button><p>网络细节只在诊断页出现，玩家只需要创建房间。</p></aside>
        <div class="setup-content">
          <template v-if="setupStep === 1"><p class="eyebrow">STEP 01 · SERVER</p><h1>连接你的联机服务</h1><p class="setup-help"><strong>本机测试：</strong>使用 127.0.0.1 前需要先运行 coordinator.exe。<br><strong>和朋友联机：</strong>这里应填写双方都能访问的服务器地址。</p><label>协调服务器<input v-model="setup.coordinator_url" placeholder="https://play.example.com"></label><label>服务器口令<input v-model="setup.deployment_token" type="password" placeholder="没有口令可留空"></label><p v-if="serverCheck" class="server-check" :class="{ ok: serverCheck.reachable }">{{ serverCheck.message }}</p></template>
          <template v-else-if="setupStep === 2"><p class="eyebrow">STEP 02 · PROFILE</p><h1>创建玩家身份</h1><p class="setup-help">用户名同时是朋友看到的昵称，也用于搜索和添加好友。</p><label>用户名<input v-model="setup.username" placeholder="player_one"></label></template>
          <template v-else-if="setupStep === 3"><p class="eyebrow">STEP 03 · READY CHECK</p><h1>检查联机环境</h1><div class="check-list"><article><i :class="{ ok: preflight?.runtime_ready }"></i><span><strong>Go 联机核心与 Wintun</strong><small>{{ preflight?.message || '正在检测…' }}</small></span></article><article><i :class="{ ok: preflight?.administrator }"></i><span><strong>管理员权限</strong><small>{{ preflight?.administrator ? '权限已就绪' : '连接虚拟网卡时需要管理员权限' }}</small></span></article></div><details><summary>高级网络设置</summary><label>STUN<input v-model="setup.stun"></label><label>中继<input v-model="setup.relay"></label><label>虚拟网卡<input v-model="setup.tun_name"></label></details></template>
          <template v-else><p class="eyebrow">STEP 04 · LAUNCH</p><h1>准备进入联机大厅</h1><div class="review"><span>服务器<strong>{{ setup.coordinator_url }}</strong></span><span>玩家<strong>@{{ setup.username }}</strong></span><span>技术栈<strong>Wails + Vue + Go</strong></span></div><p v-if="serviceError" class="setup-error">{{ serviceError }}</p></template>
          <div class="setup-actions"><button v-if="setupStep > 1" class="ghost" @click="setupStep--">返回</button><button v-if="setupStep < 4" class="primary" :disabled="checkingServer || (setupStep === 1 ? !setup.coordinator_url : setupStep === 2 ? !setup.username : false)" @click="advanceSetup">{{ setupStep === 1 && checkingServer ? '正在检测…' : setupStep === 1 ? '检测并继续' : '下一步' }}</button><button v-else class="primary" :disabled="busy" @click="completeSetup">进入联机大厅 →</button></div>
        </div>
      </section>
    </main>

    <div v-else class="workspace">
      <aside class="sidebar">
        <div class="side-brand"><span class="brand-mark">✣</span><span><strong>Virtual LAN</strong><small>联机大厅</small></span></div>
        <nav><button v-for="item in nav" :key="item.page" :class="{ active: activePage === item.page }" @click="choosePage(item.page)"><i>{{ item.icon }}</i><span>{{ item.label }}</span><em v-if="item.page === 'friends' && snapshot?.incoming.length">{{ snapshot.incoming.length }}</em><em v-if="item.page === 'chat' && rooms.reduce((sum, room) => sum + room.unread_count, 0)">{{ rooms.reduce((sum, room) => sum + room.unread_count, 0) }}</em></button></nav>
        <div class="current-room"><small>当前联机</small><strong>{{ selectedRoom?.name || '尚未进入房间' }}</strong><span>{{ networkLabel }}</span></div>
        <div class="profile"><b>{{ initials(snapshot?.me.display_name) }}</b><span><strong>{{ snapshot?.me.display_name }}</strong><small>@{{ snapshot?.me.username }}</small></span><i></i></div>
      </aside>

      <section class="content">
        <header class="page-header"><div><p class="eyebrow">{{ activePage.toUpperCase() }}</p><h2>{{ pageTitle }}</h2><span>{{ pageSubtitle }}</span></div><div class="status-pill" :class="network?.status"><i></i>{{ networkLabel }}</div></header>
        <div v-if="serviceError" class="error-banner">{{ serviceError }}</div>

        <template v-if="activePage === 'home'">
          <section class="hero"><div><p class="eyebrow">READY WHEN YOU ARE</p><h1>你好，{{ snapshot?.me.display_name }}</h1><p>开一个房间，把邀请码发给朋友，然后就可以启动游戏了。</p><div class="hero-actions"><button class="primary" @click="showCreate = true">＋ 创建房间</button><button class="ghost" @click="selectedRoom ? choosePage('room') : showJoin = true">加入房间</button></div></div><div class="join-box"><strong>有邀请码？</strong><small>输入 8 位邀请码加入朋友</small><div><input v-model="inviteCode" maxlength="8" placeholder="ABCD2345"><button @click="joinRoom">加入</button></div></div></section>
          <section class="stat-grid"><article><i class="online"></i><span>协调服务<strong>{{ state?.error ? '连接异常' : '服务正常' }}</strong></span></article><article><i :class="{ online: networkConnected }"></i><span>虚拟网络<strong>{{ networkLabel }}</strong></span></article><article><i class="online"></i><span>在线好友<strong>{{ onlineFriends.length }} 人在线</strong></span></article></section>
          <section class="dashboard-grid"><article class="panel"><div class="panel-title"><span><p class="eyebrow">CURRENT ROOM</p><h3>当前房间</h3></span><button class="text-button" @click="choosePage('room')">查看房间</button></div><div v-if="selectedRoom" class="room-summary"><b class="room-icon">⌁</b><span><strong>{{ selectedRoom.name }}</strong><small>{{ selectedRoom.members.length }} 位成员 · 邀请码 {{ selectedRoom.invite_code }}</small></span><em>{{ networkConnected ? '可以开始游戏' : '等待连接' }}</em></div><div v-else class="empty">还没有房间，创建一个开始组队。</div></article><article class="panel"><div class="panel-title"><span><p class="eyebrow">ONLINE FRIENDS</p><h3>在线好友</h3></span><button class="text-button" @click="choosePage('friends')">查看全部</button></div><div v-if="onlineFriends.length" class="mini-list"><div v-for="friend in onlineFriends.slice(0, 4)" :key="friend.id"><b>{{ initials(friend.display_name) }}</b><span><strong>{{ friend.display_name }}</strong><small>在线</small></span><i></i></div></div><div v-else class="empty">暂时没有在线好友</div></article></section>
          <section class="panel rooms-panel"><div class="panel-title"><span><p class="eyebrow">YOUR ROOMS</p><h3>最近房间</h3></span><small>{{ rooms.length }} 个房间</small></div><div v-if="rooms.length" class="room-grid"><button v-for="room in rooms" :key="room.id" @click="chooseRoom(room.id); choosePage('room')"><b>⌁</b><span><strong>{{ room.name }}</strong><small>{{ room.members.length }} 位成员</small></span><em>→</em></button></div><div v-else class="empty">还没有房间，创建一个开始联机。</div></section>
        </template>

        <template v-else-if="activePage === 'room'">
          <div class="room-toolbar"><label>当前房间<select :value="selectedRoom?.id" @change="chooseRoom(($event.target as HTMLSelectElement).value)"><option v-for="room in rooms" :key="room.id" :value="room.id">{{ room.name }}</option></select></label><button class="ghost" @click="showFriend = true">邀请好友</button><button class="primary" @click="showCreate = true">＋ 新建房间</button></div>
          <section v-if="selectedRoom" class="room-hero"><div class="room-icon large">⌁</div><div><span class="owner-chip">{{ selectedRoom.owner_id === snapshot?.me.id ? '房主' : '成员' }}</span><h1>{{ selectedRoom.name }}</h1><p>{{ networkConnected ? '虚拟局域网已就绪，可以启动游戏' : '点击连接房间，剩下的交给 Virtual LAN' }}</p></div><button class="connect-button" :class="{ connected: networkConnected }" :disabled="busy" @click="toggleTunnel">{{ networkConnected ? '断开连接' : '连接房间' }}</button></section>
          <section v-if="selectedRoom" class="room-meta"><span>房间邀请码<strong>{{ selectedRoom.invite_code }}</strong><button @click="copyInvite">复制</button></span><span>我的虚拟 IP<strong>{{ network?.virtual_ip || '连接后分配' }}</strong></span></section>
          <section v-if="selectedRoom" class="panel"><div class="panel-title"><span><h3>房间成员</h3><small>{{ selectedRoom.members.length }} 位成员 · {{ selectedRoom.members.filter(member => member.user.online).length }} 人在线</small></span><small>{{ network?.direct_peers || 0 }} 条 P2P 路径</small></div><div class="member-grid"><article v-for="member in selectedRoom.members" :key="member.user.id"><b>{{ initials(member.user.display_name) }}</b><span><strong>{{ member.user.display_name }} <small v-if="member.user.id === snapshot?.me.id">(我)</small></strong><small>@{{ member.user.username }} · {{ member.role === 'owner' ? '房主' : '成员' }}</small></span><div><em :class="memberPath(member.device_id).tone">{{ member.user.id === snapshot?.me.id ? '本机' : memberPath(member.device_id).label }}</em><small>{{ member.user.id === snapshot?.me.id ? network?.virtual_ip || '等待分配' : memberPath(member.device_id).ip }}</small></div></article></div></section>
          <section v-if="selectedRoom" class="feature-row"><button @click="choosePage('chat')"><i>◌</i><span><strong>打开房间聊天</strong><small>端到端加密消息</small></span><em>→</em></button><button @click="choosePage('files')"><i>⇅</i><span><strong>发送文件</strong><small>P2P 传输与断点续传</small></span><em>→</em></button></section>
          <section v-if="!selectedRoom" class="empty-state"><b>⌁</b><h2>还没有房间</h2><p>创建房间或输入朋友的邀请码。</p><button class="primary" @click="showCreate = true">创建房间</button></section>
        </template>

        <template v-else-if="activePage === 'friends'">
          <section class="panel"><div class="panel-title"><span><h3>好友</h3><small>添加朋友后，可以一键邀请到房间。</small></span><button class="primary" @click="showFriend = true">＋ 添加好友</button></div><div v-if="snapshot?.incoming.length" class="request-list"><h4>待处理申请</h4><article v-for="request in snapshot.incoming" :key="request.id"><b>{{ initials(request.user.display_name) }}</b><span><strong>{{ request.user.display_name }}</strong><small>@{{ request.user.username }}</small></span><button @click="acceptFriend(request.id)">接受</button></article></div><div v-if="snapshot?.friends.length" class="friend-grid"><article v-for="friend in snapshot.friends" :key="friend.id"><b>{{ initials(friend.display_name) }}</b><span><strong>{{ friend.display_name }}</strong><small>@{{ friend.username }}</small></span><em :class="{ online: friend.online }">{{ friend.online ? '在线' : '离线' }}</em></article></div><div v-else class="empty-state compact"><b>♙</b><h2>还没有好友</h2><p>输入朋友的用户名，添加后就能一起联机。</p></div></section>
        </template>

        <template v-else-if="activePage === 'chat'">
          <section class="chat-layout panel"><aside><label>聊天房间<select :value="selectedRoom?.id" @change="chooseRoom(($event.target as HTMLSelectElement).value)"><option v-for="room in rooms" :key="room.id" :value="room.id">{{ room.name }}</option></select></label><p>🔒 消息端到端加密，本机历史也加密保存。</p></aside><div class="chat-main"><header><span><h3>{{ selectedRoom?.name || '选择一个房间' }}</h3><small>实时消息已连接</small></span></header><div class="messages"><div v-if="!messages.length" class="empty">还没有消息，打个招呼吧</div><article v-for="message in messages" :key="message.id" :class="{ mine: message.sender.id === snapshot?.me.id }"><b>{{ initials(message.sender.display_name) }}</b><div><span><strong>{{ message.sender.display_name }}</strong><small>{{ formatTime(message.created_at) }}</small></span><p>{{ message.decryption_failed ? '此消息无法在本机解密' : message.text }}</p></div></article></div><form @submit.prevent="sendChat"><textarea v-model="chatText" :disabled="!selectedRoom" placeholder="发送房间消息" @keydown.enter.exact.prevent="sendChat"></textarea><button class="primary" :disabled="!chatText.trim()">发送</button></form></div></section>
        </template>

        <template v-else-if="activePage === 'files'">
          <section class="panel"><div class="panel-title"><span><h3>文件传输</h3><small>发送与接收都需要明确确认，支持断点续传。</small></span></div><div class="file-toolbar"><label>文件房间<select :value="selectedRoom?.id" @change="chooseRoom(($event.target as HTMLSelectElement).value)"><option v-for="room in rooms" :key="room.id" :value="room.id">{{ room.name }}</option></select></label><label>接收者<select v-model="fileRecipient"><option value="">选择成员</option><option v-for="member in selectedRoom?.members.filter(member => member.user.id !== snapshot?.me.id)" :key="member.user.id" :value="member.user.id">{{ member.user.display_name }}</option></select></label><button class="primary" :disabled="!networkConnected || !fileRecipient" @click="sendFile">选择文件并发送</button></div><div class="privacy-note">🔒 文件只经过虚拟局域网，发送方选择文件、接收方确认保存位置后才会传输。</div><div v-if="transfers.length" class="transfer-list"><article v-for="item in transfers" :key="item.id"><b>⇩</b><div><span><strong>{{ item.file_name }}</strong><small>{{ formatBytes(item.size) }} · {{ item.transport_path || '等待路径' }}</small></span><div class="progress"><i :style="{ width: `${fileProgress(item)}%` }"></i></div><small>{{ item.local?.status || item.status }} · {{ fileProgress(item) }}%</small></div><div class="transfer-actions"><button v-if="item.recipient_id === snapshot?.me.id && item.status === 'proposed'" @click="fileAction('accept', item.id)">接受</button><button v-if="item.recipient_id === snapshot?.me.id && item.status === 'proposed'" @click="fileAction('reject', item.id)">拒绝</button><button v-if="item.local?.status === 'transferring'" @click="fileAction('pause', item.id)">暂停</button><button v-if="['paused','failed'].includes(item.local?.status || '')" @click="fileAction('resume', item.id)">继续</button><button v-if="!['completed','cancelled','rejected'].includes(item.local?.status || item.status)" class="danger" @click="fileAction('cancel', item.id)">取消</button></div></article></div><div v-else class="empty">还没有文件传输</div></section>
        </template>

        <template v-else>
          <section class="settings-grid"><article class="panel"><div class="panel-title"><span><p class="eyebrow">ACCOUNT</p><h3>账号与服务器</h3></span></div><dl><dt>当前账号</dt><dd>@{{ snapshot?.me.username }} · {{ snapshot?.me.display_name }}</dd><dt>协调服务器</dt><dd>{{ state?.config.coordinator_url }}</dd><dt>STUN</dt><dd>{{ state?.config.stun }}</dd><dt>中继</dt><dd>{{ state?.config.relay }}</dd><dt>虚拟网卡</dt><dd>{{ state?.config.tun_name }}</dd></dl><button class="ghost" @click="reconfigure">重新配置或切换账号</button></article><article class="panel"><div class="panel-title"><span><p class="eyebrow">SYSTEM CHECK</p><h3>联机环境</h3></span><button class="text-button" @click="backend.preflight().then(value => preflight = value)">重新检测</button></div><div class="check-list"><article><i :class="{ ok: preflight?.runtime_ready }"></i><span><strong>Go 联机核心与 Wintun</strong><small>{{ preflight?.message }}</small></span></article><article><i :class="{ ok: preflight?.administrator }"></i><span><strong>管理员权限</strong><small>{{ preflight?.administrator ? '权限已就绪' : '连接时需要管理员权限' }}</small></span></article><article><i :class="{ ok: networkConnected }"></i><span><strong>虚拟网络</strong><small>{{ networkLabel }}</small></span></article></div></article></section><section class="panel diagnostics"><div class="panel-title"><span><p class="eyebrow">DIAGNOSTICS</p><h3>连接诊断</h3></span><small>仅在排查问题时查看</small></div><div class="diagnostic-grid"><span>当前状态<strong>{{ network?.status }}</strong></span><span>虚拟 IP<strong>{{ network?.virtual_ip || '—' }}</strong></span><span>直连数量<strong>{{ network?.direct_peers || 0 }}</strong></span><span>中继状态<strong>{{ network?.relay_available ? '可用' : '未就绪' }}</strong></span></div><pre>{{ network?.logs?.join('\n') || '等待连接…' }}</pre></section>
        </template>
      </section>
    </div>

    <div v-if="showCreate || showJoin || showFriend" class="modal-backdrop" @mousedown.self="showCreate = showJoin = showFriend = false"><form v-if="showCreate" class="modal" @submit.prevent="createRoom"><button type="button" class="modal-close" @click="showCreate = false">×</button><p class="eyebrow">CREATE ROOM</p><h2>创建联机房间</h2><label>房间名称<input v-model="roomName" autofocus placeholder="例如：周末生存档"></label><button class="primary" :disabled="busy || !roomName.trim()">立即创建</button></form><form v-else-if="showJoin" class="modal" @submit.prevent="joinRoom"><button type="button" class="modal-close" @click="showJoin = false">×</button><p class="eyebrow">JOIN ROOM</p><h2>加入朋友的房间</h2><label>邀请码<input v-model="inviteCode" maxlength="8" autofocus placeholder="ABCD2345"></label><button class="primary" :disabled="busy || !inviteCode.trim()">立即加入</button></form><form v-else class="modal" @submit.prevent="addFriend"><button type="button" class="modal-close" @click="showFriend = false">×</button><p class="eyebrow">ADD FRIEND</p><h2>添加好友</h2><label>朋友的用户名<input v-model="friendUsername" autofocus placeholder="player_one"></label><button class="primary" :disabled="busy || !friendUsername.trim()">发送申请</button></form></div>
    <div v-if="toastMessage" class="toast">{{ toastMessage }}</div>
  </div>
</template>
