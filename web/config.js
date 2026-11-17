// config.js — 模型配置模块。渲染进传入的容器元素，逻辑与容器形态无关：
// 容器从折叠块换成弹窗或独立页面时，本文件的加载/保存/测试逻辑不变。

// 常见错误状态码的中文提示；未命中的状态码回退到通用文案
const STATUS_TEXT = {
  400: '请求无效，请检查输入是否完整',
  401: '密钥无效',
  500: '服务内部错误',
  503: '服务未配置，请先在设置中保存配置',
};

// 服务端已知错误文本的中文映射，未命中的回退到原始文本
const MSG_TEXT = {
  'apiKey is required when baseURL changes': 'URL 已修改，请重新输入密钥',
  'apiKey is required': '请输入密钥',
  'baseURL and model are required': '请填写 Base URL 和 Model',
  'invalid request body': '请求无效',
  'upstream rejected config: check baseURL, key and model': '上游拒绝了该配置，请检查 URL、密钥与模型名',
  'cannot reach upstream, try again later': '无法连接上游服务，请稍后再试',
  'upstream server error, try again later': '上游服务出错，请稍后再试',
  'baseURL is not an OpenAI compatible chat endpoint': '该 URL 不是 OpenAI 兼容的对话端点',
  'config changed concurrently, please retry': '配置刚被其他操作修改，请重试',
}

// mountConfig 把配置表单渲染进 root 容器并绑定交互
export async function mountConfig(root) {
  root.innerHTML = `
    <details class="settings">
      <summary>模型设置</summary>
      <label>Base URL
        <input id="cfg-baseurl" type="text" placeholder="https://api.openai.com/v1">
      </label>
      <label>API Key
        <input id="cfg-key" type="password">
        <small>留空保存 = 沿用当前密钥</small>
      </label>
      <label>Model
        <input id="cfg-model" type="text" placeholder="ark-code-latest">
      </label>
      <div class="cfg-actions">
        <button id="cfg-save" type="button">保存</button>
        <button id="cfg-test" type="button">测试连接</button>
        <span id="cfg-status"></span>
      </div>
    </details>`;

  const base = root.querySelector('#cfg-baseurl');
  const key = root.querySelector('#cfg-key');
  const model = root.querySelector('#cfg-model');
  const status = root.querySelector('#cfg-status');
  let hasKey = false;

  // setMsg 在状态栏显示提示，ok 决定绿/红
  function setMsg(text, ok) {
    status.textContent = text;
    status.style.color = ok ? '#16a34a' : '#dc2626';
  }

  // friendlyError 把失败响应转成中文提示。
  // http.Error 会在文本末尾追加换行，必须 trim 才能命中映射表
  async function friendlyError(resp) {
    const text = (await resp.text()).trim();
    if (text.startsWith('verify failed')) {
      return '验证失败';
    }
    return MSG_TEXT[text] || STATUS_TEXT[resp.status] || text
  }

  // 回填当前配置；key 不回显，只提示是否已设置
  const resp = await fetch('/config');
  if (resp.ok) {
    const cfg = await resp.json();
    base.value = cfg.baseURL;
    model.value = cfg.model;
    hasKey = cfg.hasKey;
    key.placeholder = hasKey ? '已设置（更换时重新输入）' : '未设置';
  } else {
    setMsg(await friendlyError(resp), false);
  }

  // 保存：apiKey 留空表示沿用旧值（后端配合）
  root.querySelector('#cfg-save').addEventListener('click', async () => {
    setMsg('保存中…', true);
    const resp = await fetch('/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        baseURL: base.value.trim(),
        apiKey: key.value.trim(),
        model: model.value.trim(),
      }),
    });
    if (resp.ok) {
      hasKey = true;
      key.value = '';
      key.placeholder = '已设置（更换时重新输入）';
      setMsg('已保存 ✓（可点“测试连接”验证）', true);
      return;
    }
    setMsg(await friendlyError(resp), false);
  });

  // 测试连接：把表单值发给 /config/verify 做真实探测，不改动服务端配置。
  // 与保存共用同一套校验，两个按钮口径一致。
  root.querySelector('#cfg-test').addEventListener('click', async () => {
    setMsg('验证中…', true);
    let resp;
    try {
      resp = await fetch('/config/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          baseURL: base.value.trim(),
          apiKey: key.value.trim(),
          model: model.value.trim(),
        }),
      });
    } catch {
      setMsg('无法连接服务', false);
      return;
    }
    setMsg(resp.ok ? '配置有效 ✓' : await friendlyError(resp), resp.ok);
  });
}
