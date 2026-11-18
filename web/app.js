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
      bubble.textContent += JSON.parse(data).delta; // 对应后端 deltaEvent
      log.scrollTop = log.scrollHeight;            // 跟随滚动
    }
  }
});

mountConfig(document.getElementById('config-root'));
