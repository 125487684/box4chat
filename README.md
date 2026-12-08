# box4chat

基于 OpenAI 兼容协议的多会话聊天服务，自带可扩展的工具调用框架。

单二进制运行（前端资源内嵌），数据存储于本地 SQLite，不依赖任何外部服务。

## 特性

- **流式响应**：模型回答通过 SSE 逐字推送到浏览器
- **多会话**：会话按 ID 隔离，历史持久化到 SQLite，重启不丢失
- **工具调用框架**：标准 function calling 协议 + agent 循环，新增工具只需实现接口并注册
- **内置工具**：掷骰子（`roll_dice`）、时间查询（`get_time_now`）
- **可配置**：模型端点、模型名、密钥支持页面热更新，兼容任何 OpenAI 协议兼容服务
- **系统提示词**：自动注入当前日期时间，模型可感知"现在"

## 运行

```bash
# 编译
go build -o box4chat.exe .

# 设置模型密钥（永久保存到用户环境变量）
[Environment]::SetEnvironmentVariable("LLM_API_KEY", "<你的key>", "User")

# 启动
go run .
```

浏览器访问 `http://127.0.0.1:8080`，在页面"模型设置"中填写兼容服务的 Base URL 与模型名（如火山方舟、OpenAI 等），保存即可对话。
保存的配置立即热生效（无需重启），并持久化到数据库，重启后仍然保留生效。
环境变量（`LLM_BASE_URL`/`LLM_MODEL`）仅在数据库无对应配置时（如首次运行）兜底。
注意：数据库文件包含明文密钥，请勿将数据目录置于同步盘、网盘等共享位置。

数据目录默认在系统用户配置目录下（Windows 为 `%APPDATA%\box4chat`），可用 `-data` 参数指定其他位置。

## 架构

```
main.go    装配层：路由、handler、系统提示词、工具注册
llm/       协议层：OpenAI 兼容客户端、流式解析、agent 工具循环
chat/      会话层：多会话管理、消息历史
store/     存储层：SQLite 持久化（会话、消息、配置）
tools/     工具层：Tool 接口、注册表、内置工具实现
web/       前端：原生 HTML/CSS/JS，embed 进二进制
```

## 开发

```bash
go vet ./...
go test ./... -race
go build ./...
```

测试全部使用假上游（httptest）与临时目录，无需真实 API 密钥。

## License

[MIT](LICENSE)
