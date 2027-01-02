# WS 下单桥接服务

这是一个独立、高性能的 Golang 服务，**作为被动连接的 WebSocket 服务端**，接受外部客户端的信号推送，自动向多个下游（如各大加密货币交易所的 API）发起 HTTP 下单请求。

支持两种模式：
- **WS 服务端模式（默认）**：监听本地 WebSocket 端口，等待外部客户端连接后发信号下单。
- **上游 WS 客户端模式（可选）**：主动连接上游信号源（旧模式，通过配置启用）。

## 核心特性

- **被动接入**：作为 WS 服务端运行，暴露 `ws://host:port/ws` 端点，外部推送即可触发下单。
- **多客户端管理**：支持多个 WS 客户端同时连接，实时显示连接数。
- **接入密钥验证**：可选配置 `key` 参数，防止未授权接入。
- **心跳保活**：自动 Ping/Pong 心跳管理，连接断开自动清理。
- **多任务并发执行**：收到一条信号，可同时触发多个下游 API 任务。
- **完全自定义的请求模板**：不再局限于任何特定交易所，支持完全自定义 `URL`、`Method`、`Headers` 和 `Body`。
- **一键导入 cURL**：在页面上直接粘贴你在浏览器网络面板复制的 `curl` 命令，系统会自动解析并填充配置。
- **动态变量替换**：支持在请求体内使用 `{{action}}`、`{{amount}}`、`{{unit}}` 等变量，收到信号时自动替换为真实值。
- **独立代理支持**：每个任务可以配置独立的 `httpProxyUrl`。
- **纯净的文件日志**：支持在终端和 Web 页面实时查看日志，同时真实的下单流水会持久化到 `data/order.log`，并自动过滤测试干扰。
- **优雅的前端面板**：提供现代化的 Web 控制台，实时监控运行状态。

## 目录结构

项目位于当前工作目录下的 `wsorder-go` 子目录：

```text
wsorder-go/
  cmd/
    server/
      main.go              # 程序入口
  internal/
    config/
      config.go            # 配置结构体与多任务模型、JSON 持久化
    logs/
      logs.go              # 日志 ring buffer + SSE 订阅 + 文件持久化
    order/
      order.go             # 核心下单模块与 HTTP 客户端连接池
    signals/
      processor.go         # 信号处理、变量映射与任务分发
    wsclient/
      wsclient.go          # 上游 WebSocket 客户端（含自动重连与心跳）
    wsserver/
      wsserver.go          # 本地 WebSocket 服务器（用于接受外部推送）
  web/
    index.html             # 前端控制台页面
    app.js                 # 页面逻辑（表单、任务管理、SSE 监听）
    styles.css             # 额外样式（基于 Tailwind）
  go.mod
  config.json              # 运行时配置（首次启动会自动生成）
  data/
    order.log              # 真实的下单流水日志（自动生成）
  README.md
```

## Docker 部署

项目支持 Docker 部署，且配置了 GitHub Actions 进行自动化构建。

### 本地构建与运行

```bash
# 构建镜像
docker build -t wsorder-go .

# 运行容器 (映射 9946 端口，并挂载数据目录持久化配置和日志)
docker run -d \
  -p 9946:9946 \
  -v $(pwd)/data:/app/data \
  -v $(pwd)/config.json:/app/config.json \
  --name wsordergo \
  ghcr.io/kykira/wsordergo:latest
```

### 使用 Docker Compose

推荐使用 `docker-compose` 来管理服务，这样配置更直观，数据持久化更稳定。

1. 在项目根目录下确保已生成空的 `config.json`（或手动创建）：
   ```bash
   touch config.json
   ```

2. 启动服务：
   ```bash
   docker-compose up -d
   ```

3. 停止服务：
   ```bash
   docker-compose down
   ```

### GitHub Actions 自动构建

当推送代码到 `dev-next` 分支或打上版本 Tag 时，`.github/workflows/docker.yml` 会自动触发，将镜像构建并推送到 GitHub Container Registry (`ghcr.io`)。

```bash
cd wsorder-go
```

2. 运行服务（任选其一）：

```bash
# 直接运行
go run ./cmd/server

# 或先编译再运行
go build ./cmd/server && ./server
```

3. 启动后在浏览器访问：

```text
http://localhost:9946/
```

默认监听端口为 `9946`；如需修改，可：
- 在启动前设置环境变量：`export WSORDER_PORT=9101`
- 或者在生成的 `config.json` 中修改 `server.port` 字段（修改后重启服务生效）。

## 配置页面说明

打开 Web 页面后，你会看到**左侧实时日志区**和**右侧配置区**。

### 1. WS 服务端（被动接入，默认模式）

- **WS 路径**：服务端监听路径，默认 `/ws`，接入地址为 `ws://your-host:9946/ws`
- **接入密钥**：可选，客户端需通过 `?key=xxx` 参数传入才允许连接
- **启用**：开启后 WS 服务端开始接受连接
- **应用跳过信号逻辑**：开启后 WS 服务端收到的信号也会应用各任务"跳过前 N 次信号"规则
- **接入地址**：自动生成的完整 WS 地址，支持一键复制

外部客户端连接后发送 JSON 信号即可触发下单：
```json
{"type":"signal","orderID":123,"action":"buy","symbol":"BTCUSDT","timestamp":"2026-07-08 15:04:05"}
```

### 2. 上游 WebSocket（主动连接，旧模式）

- **wsUrl**：上游信号源地址，例如 `wss://example.com/ws/stream`
- **wsKey**：可选，会作为 query 参数附加到 URL 上。
- **启用上游 WS**：勾选后服务会自动连接并在断开时重连。
- **连接/断开按钮**：可以手动控制连接状态。

### 3. 任务列表与一键导入

配置面板中可以添加多条“下单任务”。每条任务独立生效：
- 点击任务卡片右上角的 **“导入 cURL”**，粘贴你的目标 API 请求。
- 导入后，**API URL**、**Method**、**Headers** 和 **Body** 会被自动填好。

### 4. 变量模板替换

在任务的 `Body` 或 `API URL` 中，你可以使用双大括号变量。当上游 WS 发来如下信号时：
```json
{"type":"signal","orderID":123,"action":"buy","timestamp":"2026-04-14 15:04:05"}
```

系统会提取这些字段并替换你配置中的变量：
- `{{action}}`：会被替换为上游传来的动作（如 `buy`、`sell`）。
- `{{orderID}}`：会被替换为信号中的订单号（如 `123`）。
- `{{amount}}` / `{{unit}}` / `{{symbol}}` / `{{tickerType}}`：也会从信号中提取并替换。

**自定义 action 映射值：**
如果你的下游 API 要求 `buy` 时传 `1`，`sell` 时传 `2`，你只需在任务底部的映射框中配置：
- `当 action=buy 时替换为`: **1**
- `当 action=sell 时替换为`: **2**

### 5. 任务条件过滤（白名单）

在任务的最底部，有一个 **允许的交易对 (Allowed Symbols)** 配置项。
- 留空：该任务将接收并处理所有交易对的信号。
- 填入 `BTCUSDT,ETHUSDT`：只有当信号里的 `symbol` 是 BTCUSDT 或 ETHUSDT 时，该任务才会被触发下单。其他币种信号将被直接跳过。

### 6. 单任务独立测试

配置好任务后，你可以直接点击任务卡片下方的 **“测试 LONG”** 或 **“测试 SHORT”**。
系统会使用该任务的配置（包含特定的代理和 Headers）发起一次真实的 HTTP 请求，方便你验证鉴权 Token 是否过期或参数格式是否正确。

*(注：单任务测试的日志只会在控制台和 Web 面板显示，带有 `[TEST]` 标记，不会污染 `data/order.log` 审计文件)*

## 信号 JSON 格式与处理逻辑

### 信号格式

外部客户端连接到 WS 服务端后，发送以下 JSON 消息即可触发下单：

```json
{
  "type": "signal",
  "orderID": 123456,
  "action": "buy",
  "symbol": "BTCUSDT",
  "tickerType": "BTCUSDT",
  "amount": "5",
  "unit": "TEN_MINUTE",
  "timestamp": "2026-07-08 15:04:05"
}
```

| 字段 | 必填 | 说明 |
|------|------|------|
| `action` | ✅ | `buy` 或 `sell` |
| `symbol` | - | 交易对，默认 `BTCUSDT` |
| `amount` | - | 下单金额 |
| `unit` | - | 时间单位，如 `TEN_MINUTE` |
| `tickerType` | - | Ticker 类型 |
| `orderID` | - | 订单追踪 ID |
| `timestamp` | - | 时间戳 |

### 处理逻辑
1. 收到信号后，系统遍历所有**已启用**的任务。
2. 如果该任务配置了 `跳过前 N 次信号`，且仍在跳过配额内，则忽略本次执行（**30 分钟内无信号则重置跳过计数**）。
3. 否则，将信号中的 `action` 和 `orderID` 注入到任务的 Body/URL 模板中。
4. 从复用连接池中获取 HTTP Client（若配有代理则走代理），并发起最终的请求。

## 注意事项

- 本服务引入了 `http.Client` 连接池机制，极大降低了高频下单时的 TCP 握手延迟并避免了端口泄漏。
- SSE 日志流包含了自动清理机制，页面在断线重连时会自动清空陈旧日志，确保监控面板的流畅与准确。
- 本项目涉及自动化交易与资产操作，请在投入生产环境前，使用测试账号或小额资金进行充分的验证。
- ApeX 任务依赖 Node（`helper/apex/sign-helper.mjs`），其余平台不会启动 Node。

---

## ApeX Omni 事件合约（type = `apex`）

接入 ApeX Omni 的「事件合约」下单：`POST /api/v3/event/create-order`。
请求同时要过 **API 层 HMAC**、**zkLink MuSig 订单签名**、**reCAPTCHA Enterprise 令牌**三层，
本服务已全部内置，配置里只需要填账号凭证与合约映射。

### 1. 任务配置

```json
{
  "id": "apex-eth",
  "name": "ApeX-ETH",
  "type": "apex",
  "enabled": true,
  "randomDelaySeconds": "0-1",
  "auth": {
    "apiKey": "……",
    "apiSecret": "……",
    "passphrase": "……",
    "l1Sig": "0x……（65 字节 onboarding personal_sign 签名）",
    "userId": "2383348966357221376",
    "accountId": "927010546055643239",
    "address": "0x……（ethereumAddress）",
    "deviceId": "……（App 抓包里的 device-id，固定不变）",
    "orderMode": "EVENT_ORDER_MODE_CASH",
    "mrrFile": "helper/apex/mrr-default.b64",
    "proxy": "http://127.0.0.1:18080"
  },
  "symbols": {
    "ETHUSDT": { "contractId": "11" }
  }
}
```

| 字段 | 说明 |
|---|---|
| `apiKey` / `apiSecret` / `passphrase` | 网页会话 `localStorage.apex_h5_user` → `sigs[address].apiKey` 里的三项 |
| `l1Sig` | 同一对象里的 `l1Sig`（钱包 onboarding 签名，用于派生 L2 私钥） |
| `userId` / `accountId` | 同一对象里的 `userId` / `accountId` |
| `address` | 可选，`apex-ethereum-address` 头 |
| `deviceId` | 可选，App 设备指纹头；留空则不发 `device-id` |
| `orderMode` | `cash` / `bonus` / `mixed`（或完整枚举），默认 `EVENT_ORDER_MODE_CASH` |
| `mrrFile` / `mrr` | reCAPTCHA 令牌刷新用的 protobuf 模板。`mrr` 为 base64 字符串；`mrrFile` 为文件路径，默认 `helper/apex/mrr-default.b64`（从 iOS App 抓包提取） |
| `proxy` | 可选，该任务独立代理（订单 / 余额 / 令牌刷新 / 结算共用） |
| `symbols[SYMBOL].contractId` | 该交易对在事件合约里的 `contractId`（未配置时任务按 `symbol not supported` 跳过并走 fallback） |

周期直接由信号里的 `period` 换算：`3m` → `180`、`5m` → `300`、`10m` → `600`、`15m` → `900`、`30m` → `1800`、`1h` → `3600`。
`action=buy` → `EVENT_DIRECTION_CALL`，`action=sell` → `EVENT_DIRECTION_PUT`。

#### 事件合约清单（来自页面 `eventConfig`）

| contractId | 名称 | 支持周期(秒) | 备注 |
|---|---|---|---|
| 10 | BTCUSDT | 180 / 300 / 600 / 900 / 1800 / 3600 | 3m/5m/10m/15m/30m/1h |
| 11 | ETHUSDT | 180 / 300 / 600 / 900 / 1800 | 无 1h |
| 12 | XAUUSDT | 180 / 300 / 600 / 1800 | 无 15m、1h |
| 13 | XAGUSDT | 180 / 300 / 600 / 1800 | 无 15m、1h |
| 14 | CLUSDT | 180 / 300 / 600 / 900 | 无 30m、1h |

最小下单 2 USDT；单笔上限随周期 100/200/500 USDT；同周期最大持仓数 BTC 5、ETH/XAU/XAG/CL 3（来自 eventConfig）。
不在该合约周期列表里的 `period` 会由服务端拒绝（业务错误，不会误下成别的周期）。

### 2. 三层签名/验证怎么做的

1. **reCAPTCHA 令牌**（`internal/apex/apex.go` → `CaptchaToken`）：
   重放 App 的 `POST https://www.recaptcha.net/recaptcha/api3/mrr`（protobuf 模板），
   从响应里截取 ≥1000 字符的 base64url 串作为 token，拼成 `google,<sitekey>,<token>`。
   该令牌一次性、约 120s 有效，所以**每单都重新取**。
2. **zkLink MuSig 订单签名**（`internal/apex/signer.go` + `helper/apex/sign-helper.mjs`）：
   `preimage = userId + clientOrderId + contractId + period + direction + amount + accountId`
   → `keccak256` → 对 `FIELD_MODULUS` 取模 → 十六进制串 UTF-8 字节 → wasm `signMusig`。
   Go 侧常驻一个 Node 子进程（首次下单时懒启动，互斥串行，崩溃自动重启一次），
   支持 `APEX_NODE` / `APEX_SIGN_HELPER` 环境变量覆盖路径。
3. **API 层 HMAC**（`SignHMAC`）：
   `APEX-SIGNATURE = base64(HMAC-SHA256(key=base64(apiSecret), msg=timestamp+"POST"+path+qs(sorted, 未 URL 编码)))`；
   实际发送的 form body 与签名消息用同一组（键排序）参数，只是 body 做了 percent-encode。

### 3. 抗识别 / 风控处理

- **TLS 指纹**：ApeX 任务用 `profiles.Safari_IOS_26_0`（与 iOS App 的 CFNetwork 一致），其他平台仍是 `Chrome_144`。
- **请求头**：按 App 抓包的字段与顺序发送（`platform: app_ios`、`package-name`、`app-mode`、`device-id`、
  `app-version`、`build-number`、`app-name`、`env`、`accept-language`、`apex-ethereum-address`…），
  每次请求生成新的 `request-id`（UUIDv4）。
- **服务器对时**：`/api/v3/time` 取交易所毫秒时钟（每任务缓存 30s），时间戳与 HMAC 用同一个值。
- **单次令牌**：每单重新取 reCAPTCHA 令牌，不复用；`RISK_NEED_CAPTCHA_TOKEN` 时换全新
  `clientOrderId` + 新令牌重试（一次下单内最多 2 次，带 350~550ms 退避抖动）。耗尽后返回
  `ErrRiskBlocked`：本次信号的 fallback 直接跳过该账号（不再每轮重试），并进入冷却
  （默认 90s，可用 `auth.riskCooldownSeconds` 按账号调整），冷却期内新信号不会再派给它。
- **随机延迟**：支持 `randomDelaySeconds`（如 `0-1`、`1-3`），同一信号多账号不会同一时刻齐发。
- **连接复用**：每任务一个长连接 tls-client（连接池复用，避免频繁握手）。

### 4. 余额与结算

- 余额：`GET /api/v3/new-account` → `eventWallets`（USDT）。
  可用余额 = `balance - pendingWithdrawAmount`（用于动态仓位/权重）；面板总额 = `balance + lockedOrderAmount`。
- 结算：`internal/settle` 每 2 分钟拉一次 `GET /api/v3/event/order-history`，
  把 `EVENT_ORDER_RESULT_WIN/LOSE` 回填到订单表并计入当日统计（WIN 的 payout = amount + pnl）。

### 5. 面板一键导入 ApeX 账号

1. 浏览器打开 `https://m.omni.apex.exchange` 并登录该账号；
2. DevTools Console 执行（`apex_h5_user` 可能在 localStorage 或 sessionStorage）：

   ```js
   copy(localStorage.getItem('apex_h5_user') || sessionStorage.getItem('apex_h5_user'))
   ```

3. 面板任意账号卡片点 **「ApeX 账号」** → 粘贴 → 自动填充：
   - `type: apex` 与 `auth`（apiKey / apiSecret / passphrase / l1Sig / userId / accountId / address）
   - `symbols`（BTCUSDT 10 / ETHUSDT 11 / XAUUSDT 12 / XAGUSDT 13 / CLUSDT 14）
   - `deviceId`（默认填抓包的 device-id）、`orderMode`（默认 CASH）、`mrrFile`（默认 `helper/apex/mrr-default.b64`）
   - `name`（ApeX）、`valueBuy/valueSell`（CALL/PUT）、`randomDelaySeconds`（0-1，若为空）
4. 点「保存配置」。

也可以粘贴 `session_json.py` 那种精简 JSON：`{apiKey:{key,secret,passphrase}, l1Sig, userId, accountId, address}`。
`proxy` 字段沿用卡片上已有值（新卡片为空，需要走代理时手动填 `http://127.0.0.1:18080`）。
`apex_h5_user` 含 `apiKey.secret` 与 `l1Sig`，属交易凭证，只在本机面板粘贴。

### 6. 测试

```bash
go test ./internal/apex/ ./internal/order/ ./internal/settle/
```

`internal/apex` 覆盖 HMAC 向量、令牌截取、定点数、订单响应解析、请求构建；
`internal/order` 覆盖 ApeX 成功下单、风控重试（新 clientOrderId/新令牌）、符号未映射、风控耗尽。
真实 wasm 签名器的测试在缺少 Node 的环境会自动 skip。
