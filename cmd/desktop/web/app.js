let appState = null;
let selectedRoomID = localStorage.getItem('selectedRoomID') || '';
let activePage = localStorage.getItem('activePage') || 'home';
let setupStep = 1;
let preflightState = null;
let pollTimer = null;
let toastTimer = null;
let eventSocket = null;
let eventRetryTimer = null;
const chats = new Map();
let fileTransfers = [];
let filesLoading = false;
const voice = {
  status:'idle', callID:'', roomID:'', peerID:'', peerName:'', pendingPayload:null,
  pc:null, localStream:null, remoteStream:null, muted:false, startedAt:0,
  statsTimer:null, callTimer:null, disconnectTimer:null,
};

const $ = (id) => document.getElementById(id);
const escapeHTML = (value = '') => String(value).replace(/[&<>'"]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;',"'":'&#39;','"':'&quot;'}[c]));
const initials = (value = '?') => [...value.trim()].slice(0, 1).join('').toUpperCase() || '?';

async function api(path, options = {}) {
  const response = await fetch(path, {headers: {'Content-Type': 'application/json'}, ...options});
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.error || `请求失败 (${response.status})`);
  return data;
}

function toast(message, error = false) {
  const element = $('toast');
  element.textContent = message;
  element.className = `toast show${error ? ' error' : ''}`;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => element.className = 'toast', 2600);
}

window.openDialog = (id) => $(id).showModal();
window.closeDialog = (id) => $(id).close();

async function refresh() {
  try {
    appState = await api('/api/bootstrap');
    if (appState.setup_required) {
      showSetup(appState.config);
      return;
    }
    showApp();
    validateVoiceNetwork();
    render();
  } catch (error) {
    toast(error.message, true);
  }
}

function showSetup(config = {}) {
	closeEvents();
  const firstDisplay = $('setupView').classList.contains('hidden');
  $('setupView').classList.remove('hidden');
  $('appView').classList.add('hidden');
  const form = $('setupForm');
  for (const [key, value] of Object.entries(config)) {
    if (form.elements[key] && value && !form.elements[key].dataset.touched) form.elements[key].value = value;
  }
  if (firstDisplay) { showSetupStep(1); loadPreflight(); }
}

function showApp() {
  $('setupView').classList.add('hidden');
  $('appView').classList.remove('hidden');
  connectEvents();
  loadPreflight();
}

function render() {
  const snapshot = appState.snapshot;
  const network = appState.network || {status:'stopped', logs:[]};
  if (!snapshot) return;
  $('profileName').textContent = snapshot.me.display_name;
  $('profileUsername').textContent = `@${snapshot.me.username}`;
  $('profileAvatar').textContent = initials(snapshot.me.display_name);
  renderRooms(snapshot.rooms || []);
  renderFriends(snapshot);
  renderNetworkBadge(network);
  renderHome(snapshot, network);
  renderSettings(snapshot, network);
  renderNavigation(snapshot, network);
}

function renderRooms(rooms) {
  $('roomCount').textContent = `${rooms.length} 个房间`;
  if (!selectedRoomID || !rooms.some(room => room.id === selectedRoomID)) selectedRoomID = rooms[0]?.id || '';
  localStorage.setItem('selectedRoomID', selectedRoomID);
  $('roomList').innerHTML = rooms.length ? rooms.slice(0, 6).map(room => {
    const online = room.members.filter(member => member.user.online).length;
    return `<div class="recent-room-item" data-room="${room.id}"><i>⌁</i><div><strong>${escapeHTML(room.name)}</strong><small>${online}/${room.members.length} 在线${room.unread_count ? ` · ${room.unread_count} 条未读` : ''}</small></div></div>`;
  }).join('') : '<div class="home-empty">还没有房间，创建一个开始联机。</div>';
  document.querySelectorAll('[data-room]').forEach(item => item.onclick = () => selectRoom(item.dataset.room, 'room'));
  const options = rooms.length ? rooms.map(room => `<option value="${escapeHTML(room.id)}">${escapeHTML(room.name)}</option>`).join('') : '<option value="">暂无房间</option>';
  for (const id of ['roomSwitcher','chatRoomSelector','fileRoomSelector']) {
    const select = $(id);
    select.innerHTML = options;
    select.disabled = !rooms.length;
    if (selectedRoomID) select.value = selectedRoomID;
  }
  const room = rooms.find(item => item.id === selectedRoomID);
  $('emptyRoom').classList.toggle('hidden', !!room);
  $('roomView').classList.toggle('hidden', !room);
  if (room) renderRoom(room);
  else {
    $('chatRoomName').textContent = '选择一个房间';
    $('fileRoomName').textContent = '选择一个房间';
    $('chatInput').disabled = true;
    $('chatSendButton').disabled = true;
    $('fileSendButton').disabled = true;
  }
}

function renderRoom(room) {
  const me = appState.snapshot.me;
  const network = appState.network;
  const isOwner = room.owner_id === me.id;
  const networkForRoom = true;
  const connectedHere = ['starting','connected','transport_only','stopping','error'].includes(network.status);
  $('roomName').textContent = room.name;
  $('chatRoomName').textContent = room.name;
  $('fileRoomName').textContent = room.name;
  $('roomRole').textContent = isOwner ? '房主' : '成员';
  const onlineCount = room.members.filter(member => member.user.online).length;
  $('memberSummary').textContent = `${room.members.length} 位成员 · ${onlineCount} 人在线`;
  $('inviteCode').textContent = room.invite_code;
  $('virtualIP').textContent = networkForRoom && network.virtual_ip ? network.virtual_ip : '连接后分配';
  $('directCount').textContent = `${networkForRoom ? network.direct_peers : 0} 条直连路径`;
  $('networkLogs').textContent = networkForRoom && network.logs?.length ? network.logs.join('\n') : '等待连接…';
  const button = $('connectButton');
  button.className = `connect-button ${connectedHere ? (network.status === 'connected' ? 'connected' : network.status === 'error' ? 'error' : 'starting') : ''}`;
  button.querySelector('span').textContent = connectedHere ? (network.status === 'connected' ? '断开网络' : network.status === 'stopping' ? '正在断开' : network.status === 'error' ? '停止并重试' : '正在连接') : '连接全局网络';
  button.disabled = network.status === 'stopping';
  button.onclick = () => connectedHere ? disconnectNetwork() : connectNetwork(room.id);
  const ready = networkForRoom && network.status === 'connected';
  $('roomReadyChip').textContent = ready ? '可以开始游戏' : networkForRoom && network.status === 'starting' ? '正在建立连接' : network.status === 'error' && networkForRoom ? '连接异常' : '等待连接';
  $('roomReadyChip').classList.toggle('ready', ready);
  $('roomReadyMessage').textContent = ready ? `全局虚拟局域网已就绪，${onlineCount} 位成员可以开始联机` : network.status === 'starting' ? '正在启动虚拟网卡并寻找在线设备…' : '登录后会自动连接全局虚拟网络';
  $('memberGrid').innerHTML = room.members.map(member => {
    const connection = memberConnection(member, me, network, room.id);
    const actions = member.user.id === me.id ? '' : `<div class="member-actions">${member.user.online && ready ? `<button data-call-member="${escapeHTML(member.user.id)}">语音</button>` : ''}${isOwner ? `<button class="remove-member" data-remove-member="${escapeHTML(member.user.id)}" title="移出房间">移除</button>` : ''}</div>`;
    return `<div class="member-card"><div class="avatar">${escapeHTML(initials(member.user.display_name))}</div><div class="member-card-copy"><strong>${escapeHTML(member.user.display_name)} ${member.user.id === me.id ? '<small style="display:inline">(我)</small>' : ''}</strong><small>@${escapeHTML(member.user.username)} ${member.role === 'owner' ? '· 房主' : ''}</small></div><div class="member-network"><span class="${connection.className}">${connection.label}</span><small>${escapeHTML(connection.ip)}</small></div>${actions}</div>`;
  }).join('');
  document.querySelectorAll('[data-remove-member]').forEach(button => button.onclick = () => removeRoomMember(room.id, button.dataset.removeMember, button));
  document.querySelectorAll('[data-call-member]').forEach(button => button.onclick = () => { $('voiceRecipient').value = button.dataset.callMember; startVoiceCall(); });
  $('copyInviteButton').onclick = async () => { await navigator.clipboard.writeText(room.invite_code); toast('邀请码已复制'); };
  renderVoice(room);
  renderFiles(room);
  loadFiles();
  renderChat(room.id);
  loadChat(room.id);
}

function memberConnection(member, me, network, roomID) {
  if (member.user.id === me.id) return {label:network.status === 'connected' ? '本机已连接' : '本机',className:network.status === 'connected' ? 'direct' : 'offline',ip:network.virtual_ip || '等待分配'};
  if (!member.user.online) return {label:'离线',className:'offline',ip:'—'};
  if (network.status !== 'connected') return {label:'等待连接',className:'offline',ip:'连接后显示'};
  const peer = (network.peers || []).find(item => item.node_id === member.device_id);
  if (!peer) return {label:'正在建立路径',className:'offline',ip:'分配中'};
  if (peer.path === 'p2p') return {label:'P2P 直连',className:'direct',ip:peer.virtual_ip || '—'};
  if (peer.path === 'udp_relay') return {label:'UDP 中继',className:'relay',ip:peer.virtual_ip || '—'};
  if (peer.path === 'quic_relay') return {label:'QUIC 中继',className:'relay',ip:peer.virtual_ip || '—'};
  if (peer.path === 'wss_relay') return {label:'WSS 中继',className:'relay',ip:peer.virtual_ip || '—'};
  return {label:'暂无可用路径',className:'offline',ip:peer.virtual_ip || '—'};
}

function selectRoom(roomID, page = activePage) {
  if (!roomID) return;
  selectedRoomID = roomID;
  localStorage.setItem('selectedRoomID', selectedRoomID);
  setPage(page);
  render();
}

const pageMeta = {
  home:['PLAY TOGETHER','联机大厅','和朋友快速进入同一个局域网'], room:['ROOM','房间','成员、连接状态与语音都在这里'],
  friends:['SOCIAL','好友','找到朋友并邀请加入当前房间'], chat:['MESSAGES','聊天','房间消息端到端加密'],
  files:['TRANSFER','文件','发送、接收与断点续传'], settings:['SETTINGS','设置与诊断','网络配置和排障信息集中在这里'],
};

function setPage(page) {
  if (!pageMeta[page]) page = 'home';
  activePage = page;
  localStorage.setItem('activePage', activePage);
  renderNavigation(appState?.snapshot, appState?.network || {});
}

function renderNavigation(snapshot, network) {
  if (!pageMeta[activePage]) activePage = 'home';
  document.querySelectorAll('.app-page').forEach(page => page.classList.toggle('hidden', page.id !== `page-${activePage}`));
  document.querySelectorAll('.nav-item').forEach(item => item.classList.toggle('active', item.dataset.page === activePage));
  const meta = pageMeta[activePage] || pageMeta.home;
  $('pageEyebrow').textContent = meta[0]; $('pageTitle').textContent = meta[1]; $('pageSubtitle').textContent = meta[2];
  if (!snapshot) return;
  const unread = snapshot.rooms.reduce((sum, room) => sum + (room.unread_count || 0), 0);
  setNavBadge('navFriendsBadge', snapshot.incoming.length);
  setNavBadge('navChatBadge', unread);
  setNavBadge('navFilesBadge', fileTransfers.filter(item => ['proposed','accepted','transferring','paused','failed'].includes(item.local?.status || item.status)).length);
  setNavBadge('navRoomBadge', network.status === 'connected' ? 1 : 0, network.status === 'connected' ? '●' : '');
}

function setNavBadge(id, count, text = '') {
  const badge = $(id); badge.textContent = text || (count > 99 ? '99+' : count || ''); badge.classList.toggle('visible', !!count);
}

function renderHome(snapshot, network) {
  const hour = new Date().getHours();
  $('homeGreeting').textContent = `${hour < 6 ? '夜深了' : hour < 12 ? '上午好' : hour < 18 ? '下午好' : '晚上好'}，${snapshot.me.display_name}`;
  const onlineFriends = snapshot.friends.filter(friend => friend.online);
  $('homeOnlineFriends').textContent = `${onlineFriends.length} 人在线`;
  $('homeFriendDot').classList.toggle('ready', onlineFriends.length > 0);
  $('homeServerStatus').textContent = appState.error ? '连接异常' : '服务正常';
  $('homeServerDot').className = appState.error ? 'failed' : 'ready';
  const connected = network.status === 'connected';
  $('homeNetworkStatus').textContent = connected ? `已连接 · ${network.virtual_ip || '正在分配地址'}` : network.status === 'starting' ? '正在建立连接' : network.status === 'error' ? '连接异常' : '尚未连接';
  $('homeNetworkDot').className = connected ? 'ready' : network.status === 'error' ? 'failed' : '';
  $('homeFriendList').innerHTML = onlineFriends.length ? onlineFriends.slice(0, 4).map(friend => `<div><div class="avatar">${escapeHTML(initials(friend.display_name))}</div><div><strong>${escapeHTML(friend.display_name)}</strong><small>在线 · 可邀请联机</small></div></div>`).join('') : '<div class="home-empty">暂时没有在线好友</div>';
  const room = snapshot.rooms.find(item => item.id === selectedRoomID) || snapshot.rooms[0];
  $('homeCurrentRoom').innerHTML = room ? `<div class="current-room-overview"><i>⌁</i><div><strong>${escapeHTML(room.name)}</strong><small>${room.members.filter(item => item.user.online).length}/${room.members.length} 在线 · ${connected ? `全局网络 ${escapeHTML(network.virtual_ip || '')}` : '等待连接'}</small></div></div>` : '还没有聊天房间；全局虚拟网络仍会自动连接。';
  $('homeRoomAction').disabled = !room;
  $('homeRoomAction').textContent = room ? '进入房间' : '暂无房间';
  $('sidebarRoomName').textContent = room?.name || '尚未进入房间';
  $('sidebarRoomStatus').textContent = connected ? `已连接 · ${network.virtual_ip || '地址分配中'}` : room ? '进入房间后点击连接' : '创建或加入房间即可开始';
}

function renderSettings(snapshot, network) {
  const config = appState.config || {};
  $('settingsAccount').textContent = `@${snapshot.me.username} · ${snapshot.me.display_name}`;
  $('settingsCoordinator').textContent = config.coordinator_url || '—';
  $('settingsSTUN').textContent = config.stun || '未配置'; $('settingsRelay').textContent = config.relay || '未配置'; $('settingsTun').textContent = config.tun_name || 'VirtualLAN';
  $('diagnosticStatus').textContent = network.status || 'stopped'; $('diagnosticIP').textContent = network.virtual_ip || '—'; $('diagnosticDirect').textContent = network.direct_peers || 0; $('diagnosticRelay').textContent = network.relay_available ? '可用' : '未就绪';
  $('settingsTunnelText').textContent = network.status === 'connected' ? `已连接 ${network.virtual_ip || ''}` : network.status === 'error' ? '连接异常，请查看下方日志' : '全局虚拟网络尚未连接';
  $('settingsTunnelDot').className = network.status === 'connected' ? 'ready' : network.status === 'error' ? 'failed' : '';
}

function renderVoice(room) {
  const me = appState.snapshot.me;
  const networkReady = appState.network?.status === 'connected' && !!appState.network?.virtual_ip;
  const recipients = room.members.filter(member => member.user.id !== me.id && member.user.online);
  const select = $('voiceRecipient');
  const previous = select.value;
  select.innerHTML = recipients.length
    ? recipients.map(member => `<option value="${escapeHTML(member.user.id)}">${escapeHTML(member.user.display_name)}</option>`).join('')
    : '<option value="">没有在线成员</option>';
  if (recipients.some(member => member.user.id === previous)) select.value = previous;
  $('voiceCallButton').disabled = voice.status !== 'idle' || !networkReady || !recipients.length || !window.RTCPeerConnection || !navigator.mediaDevices?.getUserMedia;
  $('voiceIdle').classList.toggle('hidden', voice.status !== 'idle');
  $('voiceActive').classList.toggle('hidden', voice.status === 'idle');
  $('voiceStatusLabel').textContent = voice.status === 'idle' ? '空闲' : voice.status === 'connected' ? '通话中' : voice.status === 'incoming' ? '来电' : '正在连接';
  if (voice.status === 'idle') return;
  $('voiceAvatar').textContent = initials(voice.peerName);
  $('voiceAvatar').classList.toggle('speaking', false);
  $('voicePeerName').textContent = voice.peerName || '房间成员';
  const stateText = {
    outgoing:'等待对方接听…', incoming:'邀请你进行语音通话',
    connecting:'正在建立加密音频…', connected:voiceDuration(),
  };
  $('voiceCallState').textContent = stateText[voice.status] || '正在结束…';
  $('voiceAcceptButton').classList.toggle('hidden', voice.status !== 'incoming');
  $('voiceRejectButton').classList.toggle('hidden', voice.status !== 'incoming');
  $('voiceMuteButton').classList.toggle('hidden', !['connecting','connected'].includes(voice.status));
  $('voiceHangupButton').classList.toggle('hidden', voice.status === 'incoming');
  $('voiceMuteButton').textContent = voice.muted ? '取消静音' : '静音';
}

function voiceDuration() {
  if (!voice.startedAt) return '通话已连接';
  const seconds = Math.max(0, Math.floor((Date.now() - voice.startedAt) / 1000));
  return `通话中 ${String(Math.floor(seconds / 60)).padStart(2,'0')}:${String(seconds % 60).padStart(2,'0')}`;
}

function validateVoiceNetwork() {
  if (voice.status === 'idle' || !appState) return;
  const network = appState.network || {};
  if (network.status !== 'connected' || !network.virtual_ip) {
    finishVoiceCall('虚拟局域网已断开，语音通话结束', false);
  }
}

async function refreshAudioDevices() {
  if (!navigator.mediaDevices?.enumerateDevices) return;
  const devices = await navigator.mediaDevices.enumerateDevices();
  const update = (id, kind, fallback) => {
    const select = $(id);
    const chosen = localStorage.getItem(id) || select.value;
    const matches = devices.filter(device => device.kind === kind);
    select.innerHTML = `<option value="">${fallback}</option>` + matches.map((device, index) => `<option value="${escapeHTML(device.deviceId)}">${escapeHTML(device.label || `${fallback} ${index + 1}`)}</option>`).join('');
    if (matches.some(device => device.deviceId === chosen)) select.value = chosen;
  };
  update('voiceMicSelect', 'audioinput', '系统默认麦克风');
  update('voiceSpeakerSelect', 'audiooutput', '系统默认扬声器');
  await applySpeakerDevice();
}

async function acquireVoiceStream() {
  if (!navigator.mediaDevices?.getUserMedia) throw new Error('当前浏览器不支持麦克风采集');
  const deviceID = $('voiceMicSelect').value;
  const stream = await navigator.mediaDevices.getUserMedia({video:false,audio:{
    deviceId:deviceID ? {exact:deviceID} : undefined,
    channelCount:1, echoCancellation:true, noiseSuppression:true, autoGainControl:true,
  }});
  await refreshAudioDevices();
  return stream;
}

function createVoicePeer() {
  const pc = new RTCPeerConnection({iceServers:[], bundlePolicy:'max-bundle', rtcpMuxPolicy:'require'});
  for (const track of voice.localStream.getAudioTracks()) pc.addTrack(track, voice.localStream);
  pc.ontrack = event => {
    voice.remoteStream = event.streams[0] || new MediaStream([event.track]);
    $('voiceRemoteAudio').srcObject = voice.remoteStream;
    $('voiceRemoteAudio').play().catch(() => {});
  };
  pc.onconnectionstatechange = () => {
    if (pc !== voice.pc) return;
    if (pc.connectionState === 'connected') {
      clearTimeout(voice.callTimer);
      clearTimeout(voice.disconnectTimer);
      voice.status = 'connected';
      voice.startedAt ||= Date.now();
      startVoiceStats();
      const room = appState?.snapshot?.rooms.find(item => item.id === selectedRoomID);
      if (room) renderVoice(room);
    } else if (pc.connectionState === 'failed' || pc.connectionState === 'closed') {
      finishVoiceCall('语音媒体连接已断开', false);
    } else if (pc.connectionState === 'disconnected') {
      clearTimeout(voice.disconnectTimer);
      voice.disconnectTimer = setTimeout(() => finishVoiceCall('语音网络超时，通话已结束', false), 10000);
    }
  };
  return pc;
}

function waitForIceGathering(pc) {
  if (pc.iceGatheringState === 'complete') return Promise.resolve();
  return new Promise((resolve, reject) => {
    const timeout = setTimeout(() => { cleanup(); reject(new Error('无法在虚拟网卡上收集语音地址')); }, 7000);
    const changed = () => { if (pc.iceGatheringState === 'complete') { cleanup(); resolve(); } };
    const cleanup = () => { clearTimeout(timeout); pc.removeEventListener('icegatheringstatechange', changed); };
    pc.addEventListener('icegatheringstatechange', changed);
  });
}

function virtualLANDescription(description) {
  const virtualIP = appState?.network?.virtual_ip;
  if (!virtualIP || !/^10\.231\.\d{1,3}\.\d{1,3}$/.test(virtualIP)) throw new Error('虚拟网卡地址尚未就绪');
  const seen = new Set();
  let candidateCount = 0;
  const lines = [];
  for (const line of description.sdp.split(/\r?\n/)) {
    if (!line.startsWith('a=candidate:')) { lines.push(line); continue; }
    const parts = line.split(/\s+/);
    const typeIndex = parts.indexOf('typ');
    if (parts.length < 8 || parts[2].toLowerCase() !== 'udp' || typeIndex < 0 || parts[typeIndex + 1] !== 'host') continue;
    const key = `${parts[1]}:${parts[2]}:${parts[5]}`;
    if (seen.has(key)) continue;
    seen.add(key);
    parts[4] = virtualIP;
    candidateCount++;
    lines.push(parts.join(' '));
  }
  if (!candidateCount) throw new Error('浏览器没有提供可用于虚拟网卡的 UDP 语音端口');
  return {type:description.type, sdp:lines.join('\r\n')};
}

function newVoiceID(prefix) {
  const random = crypto.randomUUID ? crypto.randomUUID().replaceAll('-','') : `${Date.now()}${Math.random().toString(36).slice(2)}`;
  return `${prefix}_${random}`;
}

async function sendVoiceSignal(kind, payload) {
  return api('/api/voice/signal', {method:'POST',body:JSON.stringify({
    room_id:voice.roomID, recipient_id:voice.peerID, call_id:voice.callID,
    signal_id:newVoiceID('voice'), kind, payload,
  })});
}

async function startVoiceCall() {
  if (voice.status !== 'idle') return;
  const room = appState?.snapshot?.rooms.find(item => item.id === selectedRoomID);
  const member = room?.members.find(item => item.user.id === $('voiceRecipient').value);
  if (!room || !member) return;
  if (!window.confirm(`呼叫 ${member.user.display_name}？\n\n继续后浏览器会请求麦克风权限，音频不会发送给协调服务器。`)) return;
  Object.assign(voice, {status:'connecting',callID:newVoiceID('call'),roomID:room.id,peerID:member.user.id,peerName:member.user.display_name,pendingPayload:null,muted:false,startedAt:0});
  const callID = voice.callID;
  renderVoice(room);
  try {
    const stream = await acquireVoiceStream();
    if (voice.callID !== callID) { stream.getTracks().forEach(track => track.stop()); return; }
    voice.localStream = stream;
    voice.pc = createVoicePeer();
    await voice.pc.setLocalDescription(await voice.pc.createOffer({offerToReceiveAudio:true}));
    await waitForIceGathering(voice.pc);
    if (voice.callID !== callID) return;
    const description = virtualLANDescription(voice.pc.localDescription);
    voice.status = 'outgoing';
    renderVoice(room);
    await sendVoiceSignal('invite', {description});
    voice.callTimer = setTimeout(() => finishVoiceCall('对方暂未接听', true), 30000);
  } catch (error) {
    finishVoiceCall(error.name === 'NotAllowedError' ? '未获得麦克风权限' : error.message, false);
  }
}

async function acceptVoiceCall() {
  if (voice.status !== 'incoming' || !voice.pendingPayload?.description) return;
  voice.status = 'connecting';
  const callID = voice.callID;
  const room = appState?.snapshot?.rooms.find(item => item.id === selectedRoomID);
  if (room) renderVoice(room);
  try {
    const stream = await acquireVoiceStream();
    if (voice.callID !== callID) { stream.getTracks().forEach(track => track.stop()); return; }
    voice.localStream = stream;
    voice.pc = createVoicePeer();
    await voice.pc.setRemoteDescription(voice.pendingPayload.description);
    await voice.pc.setLocalDescription(await voice.pc.createAnswer());
    await waitForIceGathering(voice.pc);
    if (voice.callID !== callID) return;
    const description = virtualLANDescription(voice.pc.localDescription);
    voice.pendingPayload = null;
    await sendVoiceSignal('accept', {description});
    voice.callTimer = setTimeout(() => {
      if (voice.status !== 'connected') finishVoiceCall('语音连接超时', true);
    }, 20000);
  } catch (error) {
    try { await sendVoiceSignal('reject', {reason:'media_error'}); } catch (_) {}
    finishVoiceCall(error.name === 'NotAllowedError' ? '未获得麦克风权限，已拒绝来电' : error.message, false);
  }
}

async function rejectVoiceCall() {
  if (voice.status !== 'incoming') return;
  try { await sendVoiceSignal('reject', {reason:'declined'}); } catch (_) {}
  finishVoiceCall('已拒绝语音通话', false);
}

async function handleVoiceSignal(signal) {
  if (!signal?.call_id || !signal?.sender?.id || !signal?.payload) return;
  if (signal.kind === 'invite') {
    const room = appState?.snapshot?.rooms.find(item => item.id === signal.room_id);
    const member = room?.members.find(item => item.user.id === signal.sender.id);
    if (!room || !member || appState.network?.status !== 'connected') return;
    if (voice.status !== 'idle') {
      const old = {...voice};
      Object.assign(voice, {callID:signal.call_id,roomID:signal.room_id,peerID:signal.sender.id});
      try { await sendVoiceSignal('busy', {reason:'busy'}); } catch (_) {}
      Object.assign(voice, old);
      return;
    }
    Object.assign(voice, {status:'incoming',callID:signal.call_id,roomID:signal.room_id,peerID:signal.sender.id,peerName:signal.sender.display_name,pendingPayload:signal.payload,muted:false,startedAt:0});
    selectedRoomID = signal.room_id;
    localStorage.setItem('selectedRoomID', selectedRoomID);
    voice.callTimer = setTimeout(() => rejectVoiceCall(), 30000);
    render();
    return;
  }
  if (signal.call_id !== voice.callID || signal.sender.id !== voice.peerID) return;
  if (signal.kind === 'accept' && voice.status === 'outgoing' && signal.payload.description) {
    clearTimeout(voice.callTimer);
    voice.status = 'connecting';
    try { await voice.pc.setRemoteDescription(signal.payload.description); }
    catch (error) { finishVoiceCall(`无法建立语音连接：${error.message}`, false); }
  } else if (signal.kind === 'reject') {
    finishVoiceCall('对方拒绝了语音通话', false);
  } else if (signal.kind === 'busy') {
    finishVoiceCall('对方正在通话中', false);
  } else if (signal.kind === 'hangup') {
    finishVoiceCall('对方已挂断', false);
  }
}

async function hangupVoiceCall() {
  if (voice.status === 'idle') return;
  try { await sendVoiceSignal('hangup', {reason:'user_hangup'}); } catch (_) {}
  finishVoiceCall('通话已结束', false);
}

function finishVoiceCall(message, notifyPeer) {
  if (voice.status === 'idle') return;
  if (notifyPeer && voice.peerID && voice.callID) sendVoiceSignal('hangup', {reason:'timeout'}).catch(() => {});
  const pc = voice.pc;
  voice.status = 'ending';
  voice.pc = null;
  clearTimeout(voice.callTimer);
  clearTimeout(voice.disconnectTimer);
  clearInterval(voice.statsTimer);
  pc?.close();
  voice.localStream?.getTracks().forEach(track => track.stop());
  voice.remoteStream?.getTracks().forEach(track => track.stop());
  $('voiceRemoteAudio').srcObject = null;
  Object.assign(voice, {status:'idle',callID:'',roomID:'',peerID:'',peerName:'',pendingPayload:null,pc:null,localStream:null,remoteStream:null,muted:false,startedAt:0,statsTimer:null,callTimer:null,disconnectTimer:null});
  $('voiceStats').textContent = '虚拟局域网 · 等待媒体连接';
  $('voiceAvatar').classList.remove('speaking');
  if (message) toast(message);
  const room = appState?.snapshot?.rooms.find(item => item.id === selectedRoomID);
  if (room) renderVoice(room);
}

function startVoiceStats() {
  clearInterval(voice.statsTimer);
  voice.statsTimer = setInterval(updateVoiceStats, 1000);
  updateVoiceStats();
}

async function updateVoiceStats() {
  if (!voice.pc || voice.status !== 'connected') return;
  try {
    const reports = await voice.pc.getStats();
    let inbound = null, pair = null;
    reports.forEach(report => {
      if (report.type === 'inbound-rtp' && report.kind === 'audio') inbound = report;
      if (report.type === 'candidate-pair' && report.state === 'succeeded' && (report.selected || report.nominated)) pair = report;
    });
    const parts = ['虚拟局域网'];
    if (pair?.currentRoundTripTime != null) parts.push(`延迟 ${Math.round(pair.currentRoundTripTime * 1000)} ms`);
    if (inbound) {
      const total = (inbound.packetsReceived || 0) + (inbound.packetsLost || 0);
      if (total) parts.push(`丢包 ${Math.max(0, inbound.packetsLost || 0)} (${(Math.max(0, inbound.packetsLost || 0) / total * 100).toFixed(1)}%)`);
      if (inbound.jitter != null) parts.push(`抖动 ${Math.round(inbound.jitter * 1000)} ms`);
      $('voiceAvatar').classList.toggle('speaking', (inbound.audioLevel || 0) > 0.02);
    }
    $('voiceStats').textContent = parts.join(' · ');
    $('voiceCallState').textContent = voiceDuration();
  } catch (_) {}
}

function toggleVoiceMute() {
  voice.muted = !voice.muted;
  voice.localStream?.getAudioTracks().forEach(track => { track.enabled = !voice.muted; });
  const room = appState?.snapshot?.rooms.find(item => item.id === selectedRoomID);
  if (room) renderVoice(room);
}

async function changeMicrophone() {
  localStorage.setItem('voiceMicSelect', $('voiceMicSelect').value);
  if (!voice.localStream || !voice.pc) return;
  try {
    const stream = await acquireVoiceStream();
    const track = stream.getAudioTracks()[0];
    const sender = voice.pc.getSenders().find(item => item.track?.kind === 'audio');
    await sender?.replaceTrack(track);
    voice.localStream.getTracks().forEach(item => item.stop());
    voice.localStream = stream;
    track.enabled = !voice.muted;
  } catch (error) { toast(`切换麦克风失败：${error.message}`, true); }
}

async function applySpeakerDevice() {
  const audio = $('voiceRemoteAudio');
  const deviceID = $('voiceSpeakerSelect').value;
  localStorage.setItem('voiceSpeakerSelect', deviceID);
  if (typeof audio.setSinkId !== 'function') {
    $('voiceSpeakerSelect').disabled = true;
    return;
  }
  try { await audio.setSinkId(deviceID); }
  catch (error) { toast(`切换扬声器失败：${error.message}`, true); }
}

function chatState(roomID) {
  if (!chats.has(roomID)) chats.set(roomID, {messages:[], latest:0, read:0, initialized:false, loading:false, marking:false});
  return chats.get(roomID);
}

function mergeChatMessage(state, message) {
  const pendingIndex = state.messages.findIndex(item => item.pending && item.client_id === message.client_id);
  if (pendingIndex >= 0) state.messages.splice(pendingIndex, 1);
  const existingIndex = state.messages.findIndex(item => item.id === message.id);
  if (existingIndex >= 0) state.messages[existingIndex] = {...message, confirmed:true};
  else state.messages.push({...message, confirmed:true});
  state.messages.sort((a, b) => (a.sequence || Number.MAX_SAFE_INTEGER) - (b.sequence || Number.MAX_SAFE_INTEGER));
  if (state.messages.length > 100) state.messages = state.messages.slice(-100);
  state.latest = Math.max(state.latest, message.sequence || 0);
}

async function loadChat(roomID) {
  const state = chatState(roomID);
  if (state.loading || !appState?.snapshot) return;
  state.loading = true;
  try {
    const after = state.initialized ? `&after=${state.latest}` : '';
    const history = await api(`/api/rooms/messages?room_id=${encodeURIComponent(roomID)}${after}`);
    history.messages.forEach(message => mergeChatMessage(state, message));
    state.latest = Math.max(state.latest, history.latest_sequence || 0);
    state.read = Math.max(state.read, history.read_sequence || 0);
    state.initialized = true;
    if (selectedRoomID === roomID) {
      renderChat(roomID);
      markChatRead(roomID);
    }
  } catch (error) {
    if (selectedRoomID === roomID) $('chatConnection').textContent = '消息同步失败';
  } finally {
    state.loading = false;
  }
}

function renderChat(roomID) {
  const state = chatState(roomID);
  const container = $('chatMessages');
  const me = appState.snapshot.me;
  $('chatRoomName').textContent = appState.snapshot.rooms.find(item => item.id === roomID)?.name || '选择一个房间';
  $('chatInput').disabled = !roomID;
  $('chatSendButton').disabled = !roomID;
  const nearBottom = container.scrollHeight - container.scrollTop - container.clientHeight < 55;
  if (!state.messages.length) {
    container.innerHTML = '<div class="chat-empty">还没有消息，打个招呼吧</div>';
    return;
  }
  container.innerHTML = state.messages.map(message => {
    const mine = message.sender?.id === me.id;
    const sender = message.sender?.display_name || me.display_name;
    const time = message.created_at ? new Date(message.created_at).toLocaleTimeString([], {hour:'2-digit',minute:'2-digit'}) : '';
    const status = message.failed ? '<span class="chat-state failed">发送失败</span>' : message.pending ? '<span class="chat-state">发送中…</span>' : mine ? '<span class="chat-state confirmed">✓ 已发送</span>' : '';
    const lock = message.encrypted && !message.pending ? '<span class="chat-lock" title="端到端加密">🔒</span>' : '';
    const textClass = message.decryption_failed ? 'chat-text decrypt-failed' : 'chat-text';
    return `<div class="chat-message ${mine ? 'mine' : ''}"><div class="avatar">${escapeHTML(initials(sender))}</div><div class="chat-bubble"><div class="chat-meta"><span>${escapeHTML(sender)}</span><span>${escapeHTML(time)}</span>${lock}${status}</div><div class="${textClass}">${escapeHTML(message.text || '').replace(/\n/g,'<br>')}</div></div></div>`;
  }).join('');
  if (nearBottom) container.scrollTop = container.scrollHeight;
}

async function markChatRead(roomID) {
  const state = chatState(roomID);
  if (document.visibilityState !== 'visible' || selectedRoomID !== roomID || state.marking || state.latest <= state.read) return;
  state.marking = true;
  try {
    const result = await api('/api/rooms/read', {method:'POST', body:JSON.stringify({room_id:roomID,sequence:state.latest})});
    state.read = result.read_sequence;
    const room = appState.snapshot.rooms.find(item => item.id === roomID);
    if (room) room.unread_count = result.unread_count;
  } catch (_) {
  } finally {
    state.marking = false;
  }
}

function connectEvents() {
  if (eventSocket && (eventSocket.readyState === WebSocket.OPEN || eventSocket.readyState === WebSocket.CONNECTING)) return;
  clearTimeout(eventRetryTimer);
  const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:';
  eventSocket = new WebSocket(`${scheme}//${location.host}/api/events`);
  eventSocket.onopen = () => { $('chatConnection').textContent = '实时消息已连接'; $('chatConnection').classList.add('connected'); };
  eventSocket.onmessage = event => {
    let payload;
    try { payload = JSON.parse(event.data); } catch (_) { return; }
    if ((payload.type === 'file_offer' || payload.type === 'file_status') && payload.transfer) {
      loadFiles(true);
      return;
    }
    if (payload.type === 'voice_signal' && payload.voice) {
      handleVoiceSignal(payload.voice);
      return;
    }
    if (payload.type !== 'chat_message' || !payload.room_id || !payload.message) return;
    const state = chatState(payload.room_id);
    mergeChatMessage(state, payload.message);
    if (selectedRoomID === payload.room_id) {
      renderChat(payload.room_id);
      markChatRead(payload.room_id);
    }
    refresh();
  };
  eventSocket.onclose = () => {
    eventSocket = null;
    $('chatConnection').textContent = '实时连接已断开，正在重连';
    $('chatConnection').classList.remove('connected');
    eventRetryTimer = setTimeout(connectEvents, 1800);
  };
  eventSocket.onerror = () => eventSocket?.close();
}

async function loadFiles(force = false) {
  if (filesLoading || !appState?.snapshot) return;
  filesLoading = true;
  try {
    const data = await api('/api/files');
    fileTransfers = data.transfers || [];
    const room = appState.snapshot.rooms.find(item => item.id === selectedRoomID);
    if (room) renderFiles(room);
    renderNavigation(appState.snapshot, appState.network || {});
  } catch (error) {
    if (force) toast(error.message, true);
  } finally {
    filesLoading = false;
  }
}

function renderFiles(room) {
  const me = appState.snapshot.me;
  $('fileRoomName').textContent = room.name;
  const networkReady = appState.network?.status === 'connected';
  const recipient = $('fileRecipient');
  const previousRecipient = recipient.value;
  const candidates = room.members.filter(member => member.user.id !== me.id);
  recipient.innerHTML = candidates.length
    ? candidates.map(member => `<option value="${escapeHTML(member.user.id)}">${escapeHTML(member.user.display_name)}</option>`).join('')
    : '<option value="">暂无其他成员</option>';
  if (candidates.some(member => member.user.id === previousRecipient)) recipient.value = previousRecipient;
  $('fileSendButton').disabled = !networkReady || !candidates.length;

  const transfers = fileTransfers.filter(transfer => transfer.room_id === room.id);
  const container = $('fileTransfers');
  if (!transfers.length) {
    container.innerHTML = '<div class="file-empty">还没有文件传输</div>';
    return;
  }
  container.innerHTML = transfers.map(transfer => {
    const incoming = transfer.recipient.id === me.id;
    const person = incoming ? transfer.sender : transfer.recipient;
    const local = transfer.local || {};
    const effectiveStatus = local.status || transfer.status;
    const progress = transfer.size ? Math.min(100, Math.round(((local.completed_bytes || 0) / transfer.size) * 100)) : 0;
    const progressBar = local.direction === 'incoming' && ['transferring','paused','failed','completed'].includes(effectiveStatus)
      ? `<div class="file-progress"><i style="width:${effectiveStatus === 'completed' ? 100 : progress}%"></i></div>` : '';
    const speed = effectiveStatus === 'transferring' && local.bytes_per_second ? ` · ${formatRate(local.bytes_per_second)}` : '';
    const eta = effectiveStatus === 'transferring' && local.eta_seconds ? ` · 剩余约 ${formatDuration(local.eta_seconds)}` : '';
    const path = filePathLabel(transfer.transport_path);
    const error = local.error ? `<p class="file-error">${escapeHTML(local.error)}</p>` : '';
    return `<article class="file-card">
      <div class="file-icon">⇩</div>
      <div class="file-copy"><strong title="${escapeHTML(transfer.file_name)}">${escapeHTML(transfer.file_name)}</strong><span>${incoming ? '来自' : '发送给'} ${escapeHTML(person.display_name)} · ${formatBytes(transfer.size)} <b class="file-path ${path.className}">${path.text}</b></span>${progressBar}<small>${fileStatusLabel(effectiveStatus, progress)}${speed}${eta}</small>${error}</div>
      <div class="file-actions">${fileActions(transfer, incoming, effectiveStatus, networkReady)}</div>
    </article>`;
  }).join('');
  document.querySelectorAll('[data-file-action]').forEach(button => button.onclick = () => fileAction(button.dataset.fileAction, button.dataset.transfer, button));
}

function fileActions(transfer, incoming, status, networkReady) {
  if (incoming && transfer.status === 'proposed') return `<button class="accept" data-file-action="accept" data-transfer="${transfer.id}">接受并选择位置</button><button data-file-action="reject" data-transfer="${transfer.id}">拒绝</button>`;
  if (incoming && status === 'transferring') return `<button data-file-action="pause" data-transfer="${transfer.id}">暂停</button><button class="danger" data-file-action="cancel" data-transfer="${transfer.id}">取消</button>`;
  if (incoming && (status === 'paused' || status === 'failed')) return `<button class="accept" data-file-action="resume" data-transfer="${transfer.id}" ${networkReady ? '' : 'disabled'}>继续</button><button class="danger" data-file-action="cancel" data-transfer="${transfer.id}">取消</button>`;
  if (!incoming && (transfer.status === 'proposed' || transfer.status === 'accepted')) return `<button class="danger" data-file-action="cancel" data-transfer="${transfer.id}">取消发送</button>`;
  return '';
}

function fileStatusLabel(status, progress) {
  return ({proposed:'等待接收方确认',accepted:'已接受，等待传输',waiting:'等待接收方确认',transferring:`传输中 ${progress}%`,paused:`已暂停 ${progress}%`,failed:`传输中断 ${progress}%`,cancel_pending:'正在同步取消状态',completed:'完整性校验通过，已完成',rejected:'已拒绝',cancelled:'已取消'})[status] || status;
}

function filePathLabel(path) {
  return ({p2p:{text:'P2P 直连',className:'direct'},udp_relay:{text:'UDP 中继',className:'relay'},quic_relay:{text:'QUIC 中继',className:'relay'},wss_relay:{text:'WSS 中继',className:'relay'},unavailable:{text:'无可用路径',className:'offline'},offline:{text:'对方离线',className:'offline'}})[path] || {text:'检测路径中',className:'offline'};
}

function formatBytes(bytes) {
  const units = ['B','KiB','MiB','GiB'];
  let value = Number(bytes) || 0;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
  return `${value >= 10 || unit === 0 ? value.toFixed(0) : value.toFixed(1)} ${units[unit]}`;
}

function formatRate(rate) { return `${formatBytes(rate)}/s`; }

function formatDuration(seconds) {
  const total = Math.max(1, Math.round(Number(seconds) || 0));
  if (total < 60) return `${total} 秒`;
  if (total < 3600) return `${Math.ceil(total / 60)} 分钟`;
  return `${Math.floor(total / 3600)} 小时 ${Math.ceil((total % 3600) / 60)} 分钟`;
}

async function chooseAndSendFile() {
  const recipientID = $('fileRecipient').value;
  if (!selectedRoomID || !recipientID) return;
  const button = $('fileSendButton');
  button.disabled = true;
  try {
    const picked = await api('/api/files/pick', {method:'POST', body:'{}'});
    if (picked.cancelled) return;
    const confirmed = window.confirm(`发送“${picked.file_name}” (${formatBytes(picked.size)})？\n\n确认后，对方仍需主动接受并选择保存位置。`);
    if (!confirmed) return;
    await api('/api/files/propose', {method:'POST', body:JSON.stringify({room_id:selectedRoomID,recipient_id:recipientID,selection_id:picked.selection_id})});
    toast('文件邀请已发送');
    await loadFiles(true);
  } catch (error) {
    toast(error.message, true);
  } finally {
    const room = appState?.snapshot?.rooms.find(item => item.id === selectedRoomID);
    if (room) renderFiles(room);
  }
}

async function fileAction(action, transferID, button) {
  if (action === 'cancel' && !window.confirm('确定取消这次文件传输？接收端的未完成临时文件会被删除。')) return;
  button.disabled = true;
  try {
    const result = await api(`/api/files/${action}`, {method:'POST', body:JSON.stringify({transfer_id:transferID})});
    if (!result.cancelled) toast(({accept:'已接受，开始传输',reject:'已拒绝文件',pause:'传输已暂停',resume:'继续传输',cancel:'传输已取消'})[action] || '操作完成');
    await loadFiles(true);
  } catch (error) {
    toast(error.message, true);
    button.disabled = false;
  }
}

function closeEvents() {
  clearTimeout(eventRetryTimer);
  if (eventSocket) {
    eventSocket.onclose = null;
    eventSocket.close();
    eventSocket = null;
  }
  if (voice.status !== 'idle') finishVoiceCall('登录状态已结束，语音通话已关闭', false);
}

function renderFriends(snapshot) {
  $('friendCount').textContent = snapshot.friends.length;
  $('friendEmpty').classList.toggle('hidden', snapshot.friends.length > 0);
  $('friendList').innerHTML = snapshot.friends.map(friend => `<div class="friend-item"><div class="avatar">${escapeHTML(initials(friend.display_name))}</div><div class="friend-copy"><strong>${escapeHTML(friend.display_name)}</strong><small>${friend.online ? '在线' : `@${escapeHTML(friend.username)}`}</small></div>${inviteButton(friend)}</div>`).join('');
  $('incomingSection').classList.toggle('hidden', snapshot.incoming.length === 0);
  $('incomingCount').textContent = snapshot.incoming.length;
  $('incomingList').innerHTML = snapshot.incoming.map(request => `<div class="friend-item"><div class="avatar">${escapeHTML(initials(request.user.display_name))}</div><div class="friend-copy"><strong>${escapeHTML(request.user.display_name)}</strong><small>@${escapeHTML(request.user.username)}</small></div><button class="friend-action accept" data-accept="${request.id}">接受</button></div>`).join('');
  document.querySelectorAll('[data-accept]').forEach(button => button.onclick = () => acceptFriend(button.dataset.accept));
  document.querySelectorAll('[data-invite]').forEach(button => button.onclick = () => inviteFriend(button.dataset.invite));
}

function inviteButton(friend) {
  const room = appState.snapshot.rooms.find(item => item.id === selectedRoomID);
  if (!room || room.owner_id !== appState.snapshot.me.id || room.members.some(member => member.user.id === friend.id)) return '';
  return `<button class="friend-action" data-invite="${friend.id}">邀请</button>`;
}

function renderNetworkBadge(network) {
  const badge = $('networkBadge');
  const connected = network.status === 'connected';
  const failed = network.status === 'error';
  badge.className = `network-badge ${connected ? 'connected' : failed ? 'error' : network.status === 'starting' || network.status === 'stopping' ? 'starting' : 'offline'}`;
  badge.querySelector('span').textContent = connected ? `已连接 · ${network.virtual_ip || '获取地址中'}` : failed ? '连接异常' : network.status === 'starting' ? '正在连接好友' : network.status === 'stopping' ? '正在断开' : '等待联机';
}

async function connectNetwork(roomID) {
  try { await api('/api/network/connect', {method:'POST', body:JSON.stringify({room_id:roomID})}); toast('正在连接全局虚拟网络'); await refresh(); }
  catch (error) { toast(error.message, true); }
}

async function disconnectNetwork() {
  if (voice.status !== 'idle') await hangupVoiceCall();
  try { await api('/api/network/disconnect', {method:'POST', body:'{}'}); toast('正在安全断开'); await refresh(); }
  catch (error) { toast(error.message, true); }
}

async function acceptFriend(requestID) {
  try { await api('/api/friends/accept', {method:'POST', body:JSON.stringify({request_id:requestID})}); toast('已成为好友'); await refresh(); }
  catch (error) { toast(error.message, true); }
}

async function inviteFriend(userID) {
  if (!selectedRoomID) return;
  try { await api('/api/rooms/invite', {method:'POST', body:JSON.stringify({room_id:selectedRoomID,user_id:userID})}); toast('好友已加入房间'); await refresh(); }
  catch (error) { toast(error.message, true); }
}

async function removeRoomMember(roomID, userID, button) {
  if (!window.confirm('确定将这位成员移出房间？其当前联机权限会立即失效。')) return;
  button.disabled = true;
  try {
    await api('/api/rooms/remove-member', {method:'POST', body:JSON.stringify({room_id:roomID,user_id:userID})});
    toast('成员已移出，旧票据已撤销');
    await refresh();
  } catch (error) {
    button.disabled = false;
    toast(error.message, true);
  }
}

function showSetupStep(step) {
  setupStep = Math.max(1, Math.min(4, step));
  document.querySelectorAll('[data-setup-step]').forEach(panel => panel.classList.toggle('hidden', Number(panel.dataset.setupStep) !== setupStep));
  document.querySelectorAll('[data-setup-nav]').forEach(item => item.classList.toggle('active', Number(item.dataset.setupNav) === setupStep));
  if (setupStep === 3) loadPreflight();
  if (setupStep === 4) updateSetupReview();
}

function validateSetupStep(step) {
  const panel = document.querySelector(`[data-setup-step="${step}"]`);
  const fields = [...panel.querySelectorAll('input[required]')];
  for (const field of fields) {
    if (!field.checkValidity()) { field.reportValidity(); return false; }
  }
  if (step === 1) {
    try {
      const parsed = new URL($('setupForm').elements.coordinator_url.value);
      if (!['http:','https:'].includes(parsed.protocol)) throw new Error();
    } catch (_) { toast('请填写有效的 HTTP 或 HTTPS 服务器地址', true); return false; }
  }
  return true;
}

function updateSetupReview() {
  const form = $('setupForm');
  $('reviewServer').textContent = form.elements.coordinator_url.value || '—';
  $('reviewPlayer').textContent = `@${form.elements.username.value || '—'}`;
  $('reviewAdapter').textContent = form.elements.tun_name.value || 'VirtualLAN';
}

async function loadPreflight() {
  try {
    preflightState = await api('/api/preflight');
    applyPreflight('setup', preflightState);
    applyPreflight('settings', preflightState);
  } catch (error) {
    const failed = {runtime_ready:false,administrator:false,message:error.message};
    applyPreflight('setup', failed); applyPreflight('settings', failed);
  }
}

function applyPreflight(prefix, state) {
  const runtimeDot = $(`${prefix}RuntimeDot`); const adminDot = $(`${prefix}AdminDot`);
  if (!runtimeDot || !adminDot) return;
  runtimeDot.className = state.runtime_ready ? 'ready' : 'failed';
  adminDot.className = state.administrator ? 'ready' : 'failed';
  $(`${prefix}RuntimeText`).textContent = state.runtime_ready ? '组件完整，可以创建虚拟网卡' : (state.message || '缺少运行组件');
  $(`${prefix}AdminText`).textContent = state.administrator ? '权限已就绪' : '当前未提升权限，启动全局虚拟网卡时可能失败';
}

$('setupForm').addEventListener('submit', async event => {
  event.preventDefault();
  const button = event.currentTarget.querySelector('button[type=submit]');
  button.disabled = true; $('setupError').textContent = '';
  try {
    const payload = Object.fromEntries(new FormData(event.currentTarget));
    payload.display_name = payload.username;
    await api('/api/setup', {method:'POST', body:JSON.stringify(payload)});
    activePage = 'home'; localStorage.setItem('activePage', activePage);
    toast('设置完成，欢迎进入联机大厅'); await refresh();
  } catch (error) { $('setupError').textContent = error.message; }
  finally { button.disabled = false; }
});

document.querySelectorAll('#setupForm input').forEach(input => input.addEventListener('input', () => input.dataset.touched = '1'));
document.querySelectorAll('[data-setup-next]').forEach(button => button.onclick = () => { if (validateSetupStep(setupStep)) showSetupStep(setupStep + 1); });
document.querySelectorAll('[data-setup-back]').forEach(button => button.onclick = () => showSetupStep(setupStep - 1));
document.querySelectorAll('[data-setup-nav]').forEach(button => button.onclick = () => { const target = Number(button.dataset.setupNav); if (target < setupStep) showSetupStep(target); else if (target === setupStep + 1 && validateSetupStep(setupStep)) showSetupStep(target); });
$('setupRecheckButton').onclick = loadPreflight;
$('homeCreateButton').onclick = () => openDialog('createRoomDialog');
$('roomCreateButton').onclick = () => openDialog('createRoomDialog');
$('homeOpenRoomButton').onclick = () => appState?.snapshot?.rooms.length ? setPage('room') : openDialog('createRoomDialog');
$('homeRoomAction').onclick = () => setPage('room');
$('roomInviteFriendButton').onclick = () => setPage('friends');
$('openChatButton').onclick = () => setPage('chat');
$('openFilesButton').onclick = () => setPage('files');
$('addFriendButton').onclick = () => openDialog('addFriendDialog');
document.querySelectorAll('[data-create-room]').forEach(button => button.onclick = () => openDialog('createRoomDialog'));
document.querySelectorAll('[data-join-room]').forEach(button => button.onclick = () => openDialog('joinRoomDialog'));
document.querySelectorAll('[data-add-friend]').forEach(button => button.onclick = () => openDialog('addFriendDialog'));
document.querySelectorAll('[data-go-page]').forEach(button => button.onclick = () => setPage(button.dataset.goPage));
document.querySelectorAll('.nav-item').forEach(button => button.onclick = () => setPage(button.dataset.page));
for (const id of ['roomSwitcher','chatRoomSelector','fileRoomSelector']) $(id).onchange = event => selectRoom(event.target.value, id === 'roomSwitcher' ? 'room' : id === 'chatRoomSelector' ? 'chat' : 'files');
$('settingsRecheckButton').onclick = loadPreflight;
$('settingsRepairButton').onclick = async () => {
  if (!confirm('修复会暂时断开网络，检查 Wintun 驱动和数据环，清理 VirtualLAN 的旧 IP/路由后自动重新连接。\n\n不会删除其他软件的虚拟网卡，是否继续？')) return;
  const button = $('settingsRepairButton'); button.disabled = true; button.textContent = '正在修复…';
  try {
    const result = await api('/api/network/repair', {method:'POST', body:'{}'});
    toast(`虚拟网卡修复完成 · Wintun ${result.driver_version}`);
    await refresh();
  } catch (error) { toast(error.message, true); }
  finally { button.disabled = false; button.textContent = '修复 VirtualLAN 虚拟网卡'; }
};
$('reconfigureButton').onclick = async () => {
  if (!window.confirm('重新配置会断开当前虚拟网络，并返回首次设置向导。继续吗？')) return;
  try { await api('/api/logout', {method:'POST',body:'{}'}); await refresh(); } catch (error) { toast(error.message, true); }
};

$('createRoomForm').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  try { const data = Object.fromEntries(new FormData(form)); const room = await api('/api/rooms', {method:'POST', body:JSON.stringify(data)}); selectedRoomID = room.id; activePage = 'room'; localStorage.setItem('activePage', activePage); closeDialog('createRoomDialog'); form.reset(); toast('房间创建成功，可以邀请朋友了'); await refresh(); }
  catch (error) { toast(error.message, true); }
});

$('joinRoomForm').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  try { const data = Object.fromEntries(new FormData(form)); const room = await api('/api/rooms/join', {method:'POST', body:JSON.stringify(data)}); selectedRoomID = room.id; activePage = 'room'; localStorage.setItem('activePage', activePage); closeDialog('joinRoomDialog'); form.reset(); toast('已加入房间，连接后即可开始游戏'); await refresh(); }
  catch (error) { toast(error.message, true); }
});

$('homeJoinForm').addEventListener('submit', async event => {
  event.preventDefault();
  const input = event.currentTarget.elements.invite_code;
  try { const room = await api('/api/rooms/join', {method:'POST',body:JSON.stringify({invite_code:input.value})}); input.value=''; selectedRoomID=room.id; activePage='room'; localStorage.setItem('activePage', activePage); toast('已加入朋友的房间'); await refresh(); }
  catch (error) { toast(error.message, true); }
});

$('chatForm').addEventListener('submit', async event => {
  event.preventDefault();
  if (!selectedRoomID || !appState?.snapshot) return;
  const input = $('chatInput');
  const text = input.value.trim();
  if (!text) return;
  const clientID = crypto.randomUUID ? crypto.randomUUID() : `client-${Date.now()}-${Math.random().toString(36).slice(2)}`;
  const state = chatState(selectedRoomID);
  const pending = {
    id:`pending-${clientID}`, client_id:clientID, room_id:selectedRoomID, text,
    sender:appState.snapshot.me, created_at:new Date().toISOString(), pending:true,
  };
  state.messages.push(pending);
  input.value = '';
  $('chatSendButton').disabled = true;
  renderChat(selectedRoomID);
  $('chatMessages').scrollTop = $('chatMessages').scrollHeight;
  try {
    const confirmation = await api('/api/rooms/message', {method:'POST', body:JSON.stringify({room_id:selectedRoomID,client_id:clientID,text})});
    mergeChatMessage(state, confirmation.message);
    renderChat(selectedRoomID);
  } catch (error) {
    const failed = state.messages.find(message => message.client_id === clientID);
    if (failed) { failed.pending = false; failed.failed = true; }
    renderChat(selectedRoomID);
    toast(error.message, true);
  } finally {
    $('chatSendButton').disabled = false;
    input.focus();
  }
});

$('chatInput').addEventListener('keydown', event => {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault();
    $('chatForm').requestSubmit();
  }
});

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible' && selectedRoomID) markChatRead(selectedRoomID);
});

async function searchFriends() {
  const query = $('friendSearchInput').value.trim();
  if (!query) return;
  $('searchResults').innerHTML = '<p>正在搜索…</p>';
  try {
    const data = await api(`/api/users?q=${encodeURIComponent(query)}`);
    $('searchResults').innerHTML = data.users.length ? data.users.map(user => `<div class="search-result"><div class="avatar">${escapeHTML(initials(user.display_name))}</div><div><strong>${escapeHTML(user.display_name)}</strong><small>@${escapeHTML(user.username)}</small></div><button class="friend-action" data-request="${escapeHTML(user.username)}">添加</button></div>`).join('') : '<p>没有找到用户</p>';
    document.querySelectorAll('[data-request]').forEach(button => button.onclick = () => requestFriend(button.dataset.request));
  } catch (error) { $('searchResults').innerHTML = `<p>${escapeHTML(error.message)}</p>`; }
}

async function requestFriend(username) {
  try { await api('/api/friends/request', {method:'POST', body:JSON.stringify({username})}); toast('好友申请已发送'); closeDialog('addFriendDialog'); await refresh(); }
  catch (error) { toast(error.message, true); }
}

$('friendSearchButton').onclick = searchFriends;
$('friendSearchInput').addEventListener('keydown', event => { if (event.key === 'Enter') searchFriends(); });
$('fileSendButton').onclick = chooseAndSendFile;
$('voiceCallButton').onclick = startVoiceCall;
$('voiceAcceptButton').onclick = acceptVoiceCall;
$('voiceRejectButton').onclick = rejectVoiceCall;
$('voiceMuteButton').onclick = toggleVoiceMute;
$('voiceHangupButton').onclick = hangupVoiceCall;
$('voiceMicSelect').onchange = changeMicrophone;
$('voiceSpeakerSelect').onchange = applySpeakerDevice;
navigator.mediaDevices?.addEventListener?.('devicechange', () => refreshAudioDevices().catch(() => {}));
refreshAudioDevices().catch(() => {});

refresh();
pollTimer = setInterval(refresh, 2000);
