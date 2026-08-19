// Package svc 是守护进程层：一个长期运行的桥接服务，通过蓝牙 LE 维护 N 台已配对的
// 美的/华凌空调，并把它们的状态与控制暴露给 Home Assistant——经 MQTT（带 HA MQTT
// 发现）+ 一个轻量 HTTP 健康/控制端点。
//
// 它是 CLI 之外唯一长期持有 internal/ac 的消费者。本包负责：
//   - 已配对设备注册表（与 CLI 共用 ~/.midea-ble-go/known_devices.json，所以用
//     `midea-ble-go probe` 配对的设备在此处可见，反之亦然）；
//   - Manager 打开 + 握手每一台已配置的空调，保持常连接（always-on + keepalive），
//     并以带封顶的指数退避重连，把设备侧 Watch() 推送扇出给订阅者；
//   - MQTT 客户端发布 HA 发现 + 状态，并订阅命令主题；HA 内置的 MQTT 集成会自动
//     创建 climate / switch / sensor 实体，无需任何 HACS 自定义组件；
//   - 配对流程（扫描 + 握手），可经 `midea-ble-mqtt pair` 子命令或 HTTP /pair 触发；
//   - 健康端点按设备报告 在线/离线、RSSI 与最近错误。
//
// 状态同步策略（始终同步）：
//  1. 推送：设备侧 Watch() 推送即时流向 MQTT（Session 的 pub/sub 已去重 + 缓冲）。
//  2. 拉取：每台设备一个轮询器，按 poll_interval（默认 60s）调用 Snapshot()；任何
//            漂移（红外遥控改动、漏推）都会被重新发布。
//  3. 重连：每次（重）连后 Session 会做一次全量查询；Manager 额外强制做一次完整
//            MQTT 重发，让 HA 立即反映重连后的真实状态。
//  4. 应答：每条 HA 命令 → Set() → 读-改-写 → 返回的 *ac.Status 作为新状态回发，
//            HA 在一个往返内看到改动确认。
//
// 本包仅依赖 internal/ac（及间接的 internal/ble / internal/proto）。测试用
// internal/ac/sessiontest 作为 Dialer，可离线运行——无需蓝牙适配器、无需 MQTT broker。
package svc