# WorkBuddy Api Lite 控制台

自托管的 Go 单文件服务，支持多账号授权、自动签到、OpenAI 兼容聊天接口和请求日志。仅供个人在授权范围内使用，请遵守上游服务条款。管理界面和服务入口在 cmd/lite。登录辅助程序和 internal 中的协议代码来自 [workbuddy2api-panel v2026.12.19.1002](https://github.com/misakano7545/workbuddy2api-panel/tree/v2026.12.19.1002)，保留原 MIT 许可证。无需运行旧面板。

## 使用

打开 http://127.0.0.1:7864/ ，输入管理员邮箱和密码，点击「添加账号」，在 CodeBuddy 国内站完成授权。要添加更多账号，请先切换上游登录身份。再次授权相同用户会更新凭据。移除只删除本服务保存的授权。

- 授权后立即尝试签到，每天北京时间 09:00 和 21:00 检查，跳过当天已签到的账号。
- 「显示密钥」可取得独立 API Key。客户端以 Bearer 方式使用。Base URL 为 http://127.0.0.1:7864/v1，支持 GET /v1/models 和 POST /v1/chat/completions。
- 默认按账号轮换。在「反代 API」选择优先账号并保存后，所有客户端优先使用该账号，可重试的失败会切换到其他账号。移除优先账号自动恢复轮换。模型列表来自当次成功响应的账号。仅实现 Chat Completions，支持 stream=true。
- 请求日志保留最近 500 次 /v1/ 请求，写入 requests.json，可按模型、账号、接口、状态码搜索。运行日志保留最近 200 条，不保存提示词或回复。管理员会话有效期 12 小时，新登录使旧会话失效。
- 使用内网 HTTP，限可信网络。外网部署前需配置 HTTPS 与访问控制。

## 运维

systemd 服务名为 wblite，程序在 /opt/wb-lite/wblite，工作目录为 /opt/wb-lite/runtime。通过「账号与密码」验证当前密码后，可分别修改登录邮箱或密码，保存后需重新登录，新密码至少 7 个字符，最多 72 字节，使用随机盐和 Argon2id 哈希保存在 password 文件中，保存后立即生效。新部署需在工作目录中预置 admin-email 和 password 文件，权限 0600，归服务用户所有。首次启动会将原有明文密码转为哈希，旧版 bcrypt 密码可继续使用，改密后切换到 Argon2id。api-key 由服务随机生成。请保护整个工作目录，accounts 包含授权令牌。备份时停止服务并妥善加密备份。

使用 Go 1.26.10 或兼容工具链。Linux amd64 构建命令如下。

```sh
go test ./cmd/lite
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o wblite ./cmd/lite
```

服务读取 LISTEN，默认仅监听 127.0.0.1:7864。新安装时以独立非特权用户启动，在上述私有工作目录中运行。
