import { mountConfig } from './config.js';

// 前端逻辑：提交消息，用 fetch 读 SSE 流，逐段追加渲染。
const log = document.getElementById('log');
const form = document.getElementById('form');
const input = document.getElementById('msg');

// 会话 ID 存 URL hash($s=xxx) : 刷新不丢，可复制链接
function currentSessionId() {
  const m = location.hash.match(/^#s=([0-9a-f]+)$/);
  return m ? m[1] : '';
}
function setSessionId(id) {
  history.replaceState(null, '', id ? '#s=' + id : location.pathname);
}

// renderSessionList 拉取会话列表渲染，当前会话高亮
async function renderSessionList() {
  const resp = await fetch('/sessions');
  if (!resp.ok) return;
  const list = await resp.json();
  const box = document.getElementById('sessions');
  box.innerHTML = '';  // 清空重建，无注入面
  const cur = currentSessionId();
  for (const s of list) {
    const item = document.createElement('div');
    item.className = 'sess-item' + (s.id === cur ? ' active' : '');
    item.dataset.id = s.id;

    const title = document.createElement('span');
    title.className = 'title';
    title.textContent = s.title || '(无标题)';

    const meta = document.createElement('span');
    meta.className = 'meta';
    meta.textContent = new Date(s.createdAt * 1000).toLocaleString() + ' · ' + s.msgCount + ' 条';

    item.append(title, meta);
    item.addEventListener('click', () => loadSession(s.id));
    box.appendChild(item);
  }
}

// loadSession 切换指定会话，渲染历史消息
async function loadSession(id) {
  setSessionId(id);
  const resp = await fetch('/sessions/' + id);
  if (!resp.ok) return;
  renderMessages(await resp.json());
  renderSessionList(); // 重绘以更新高亮
}

// renderMessages 用历史消息重绘聊天区
function renderMessages(msgs) {
  log.innerHTML = '';
  for (const m of msgs) {
    append(m.role).textContent = m.content;
  }
  log.scrollTop = log.scrollHeight;
}

// 新会话：清 hash 和气泡，下次发消息服务端自动分配新 ID
document.getElementById('new-session').addEventListener('click', () => {
  setSessionId('');
  log.innerHTML = '';
});

// append 创建一条消息气泡并返回内容节点
function append(role) {
  const div = document.createElement('div');
  div.className = 'msg ' + role;
  log.appendChild(div);
  return div;
}

form.addEventListener('submit', async (e) => {
  e.preventDefault();
  const message = input.value.trim();
  if (!message) return;
  input.value = '';

  append('user').textContent = message;
  const bubble = append('assistant');
  const statusEl = append('assistant tool-status'); // 状态提示行（收到正文后移除）

  const resp = await fetch('/chat', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ message, sessionId: currentSessionId() || undefined }),
  });
  const sid = resp.headers.get('X-Session-Id');
  if (sid) setSessionId(sid); // 首次请求后将服务端分配的 ID 记录进 URL

  // 逐块读响应体，按 SSE 帧格式手动切分（fetch 不内置 EventSource 的 POST 支持）
  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buf = '';

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });

    const frames = buf.split('\n\n'); // SSE 事件以空行分隔
    buf = frames.pop();               // 末尾可能是半截，留到下一轮

    for (const frame of frames) {
      if (!frame.startsWith('data: ')) continue;
      const data = frame.slice(6);

      if (data === '[DONE]') continue;
      if (data === '[ERROR]') {
        bubble.textContent += '\n[出错，请查看服务端日志]';
        continue;
      }
      const obj = JSON.parse(data);
      if (obj.status !== undefined) {
        statusEl.textContent = obj.status;   // 状态事件：更新提示行
      } else {
        statusEl.remove();                   // 收到正文：移除状态提示
        bubble.textContent += obj.delta;     // 对应后端 deltaEvent
      }
      log.scrollTop = log.scrollHeight;      // 跟随滚动
    }
  }
  statusEl.remove(); // 边界清理：全程无正文时不残留提示行
  renderSessionList();
});

renderSessionList();
if (currentSessionId()) {
  // 刷新页面时回复当前会话的消息显示
  loadSession(currentSessionId());
}

mountConfig(document.getElementById('config-root'));
