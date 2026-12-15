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

// truncateText 前端截断摘要（多字节安全：按字符切）
function truncateText(s, n) {
  return s.length <= n ? s : s.slice(0, n) + '...';
}

// append 创建一条消息气泡并返回内容节点
function append(role) {
  const div = document.createElement('div');
  div.className = 'msg ' + role;
  log.appendChild(div);
  return div;
}

// SCROLL_STICK_PX 判定是否移动用户视口的容差（px）
const SCROLL_STICK_PX = 40;

// isNearBottom 判断用户视口底边是否距离内容底边不足容差
function isNearBottom() {
  return log.scrollTop +log.clientHeight >= log.scrollHeight - SCROLL_STICK_PX;
}

// ===== 跳到底部按钮：与粘性判定共用同一个几何结论 =====
const jumpBtn = document.getElementById('jump-bottom');

// scroll 事件在任何滚动（用户或程序）时触发，是最省事的显隐更新点
log.addEventListener('scroll', () => {
  jumpBtn.classList.toggle('visible', !isNearBottom());
});

// 点击平滑跳底
jumpBtn.addEventListener('click', () => {
  log.scrollTo({ top: log.scrollHeight, behavior: 'smooth' });
});

form.addEventListener('submit', async (e) => {
  e.preventDefault();
  const message = input.value.trim();
  if (!message) return;
  input.value = '';

  append('user').textContent = message;
  const bubble = append('assistant');
  const statusEl = append('assistant tool-status'); // 状态提示行（收到正文后移除）
  log.scrollTop = log.scrollHeight;

  let confirmCard = null;

  // showConfirmCard 渲染确认卡片，点击按钮回传决定
  function showConfirmCard(c) {
    confirmCard = document.createElement('div');
    confirmCard.className = 'confirm-card';

    // 摘要：服务端已生成人类可读文案（c.summary），前端折叠换行 + 截断
    const text = (c.summary || '').replaceAll('\n', ' ');
    const info = document.createElement('div');
    info.className = 'confirm-info';
    info.textContent = `工具 ${c.tool} 请求执行${text ? '：' + truncateText(text, 50) : ''}`;

    // 完整信息按需展开：人类可读摘要的全文（原始换行格式保留）
    if (c.summary || c.args) {
      const details = document.createElement('details');
      const sum = document.createElement('summary');
      sum.textContent = '查看完整信息';
      const full = document.createElement('pre');
      full.className = 'confirm-full';
      full.textContent = c.summary || c.args; // 优先人类摘要，无则回退原始参数
      details.append(sum, full);
      info.appendChild(details);
    }

    const row = document.createElement('div');
    row.className = 'confirm-actions';
    const allow = document.createElement('button');
    allow.textContent = '允许';
    const deny = document.createElement('button');
    deny.textContent = '拒绝';
    allow.addEventListener('click', () => respondConfirm(c.id, true));
    deny.addEventListener('click', () => respondConfirm(c.id, false));
    row.append(allow, deny);
    confirmCard.append(info, row);
    log.appendChild(confirmCard);
    log.scrollTop = log.scrollHeight;
  }

  // respondConfirm 回传用户决定并移除卡片
  async function respondConfirm(id, approved) {
    if (confirmCard) { confirmCard.remove(); confirmCard = null; }
    await fetch('/tool/confirm', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ id, approved }),
    });
    if (!approved) statusEl.textContent = '已拒绝工具执行';
  }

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
      const stick = isNearBottom();
      if (obj.confirm !== undefined) {
        showConfirmCard(obj.confirm);              // 确认卡片：等用户决定
        continue;
      }
      if (obj.status !== undefined) {
        statusEl.textContent = obj.status;   // 状态事件：更新提示行
      } else {
        statusEl.remove();                   // 收到正文：移除状态提示
        bubble.textContent += obj.delta;     // 对应后端 deltaEvent
      }
      if (stick) {
        log.scrollTop = log.scrollHeight;      // 跟随滚动
      }
    }
  }
  statusEl.remove(); // 边界清理：全程无正文时不残留提示行
  if (confirmCard) { confirmCard.remove(); confirmCard = null; } // 超时场景兜底
  renderSessionList();
});

renderSessionList();
if (currentSessionId()) {
  // 刷新页面时回复当前会话的消息显示
  loadSession(currentSessionId());
}

mountConfig(document.getElementById('config-root'));

// ===== 主题切换：自动(跟随系统) → 浅色 → 深色 循环，localStorage 记忆选择 =====
const THEME_KEY = 'box4chat-theme';
const THEME_LABEL = { auto: '主题：自动', light: '主题：浅色', dark: '主题：深色' };
const themeBtn = document.getElementById('theme-toggle');

// applyTheme 把主题落到 html 的 data-theme 属性上（CSS 据此选变量组）
function applyTheme(mode) {
  if (mode === 'auto') {
    delete document.documentElement.dataset.theme; // 无属性 = 跟随系统
  } else {
    document.documentElement.dataset.theme = mode;
  }
  themeBtn.textContent = THEME_LABEL[mode];
}

let themeMode = 'auto';
try { themeMode = localStorage.getItem(THEME_KEY) || 'auto'; } catch { /* 存储不可用时降级为自动 */ }
applyTheme(themeMode);

themeBtn.addEventListener('click', () => {
  themeMode = { auto: 'light', light: 'dark', dark: 'auto' }[themeMode];
  try { localStorage.setItem(THEME_KEY, themeMode); } catch { /* 降级：仅本次会话生效 */ }
  applyTheme(themeMode);
});
