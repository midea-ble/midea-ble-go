# midea-ble-mqtt 守护进程

`midea-ble-mqtt` 是一个长期运行的服务，把 N 台已配对的美的/华凌空调经蓝牙 LE 直连，
并把状态/控制桥接到 Home Assistant——通过 MQTT（带 HA 自动发现）+ 一个轻量 HTTP 健康
/控制端点。无需 HACS 自定义组件，HA 内置的 MQTT 集成即可自动创建 climate / switch /
sensor 实体。

## 工作原理

```
Home Assistant (MQTT 集成)
      ↕  MQTT（发现 + 状态 + 命令）
midea-ble-mqtt（Linux 守护进程）
      ↕  BLE LE（直连，不经 App / 云端）
美的 / 华凌空调 × N
```

状态同步策略（始终同步）：
1. **推送**：设备侧 Watch() 推送即时流向 MQTT。
2. **拉取**：每台设备一个轮询器，按 `poll_interval`（默认 60s）调用 `Snapshot()`，调和漂移。
3. **重连**：每次重连后强制全量 MQTT 重发。
4. **应答**：每条 HA 命令 → `Set()` → 返回的 `*Status` 作为新状态回发。

## 安装

```bash
# 从源码编译
git clone https://github.com/sorinyang/midea-ble-go.git
cd midea-ble-go
make build-mqtt

# 或直接安装
make install-mqtt
```

## 配对空调

守护进程运行前，先用 `pair` 子命令扫描并配对空调（需蓝牙适配器在范围内）：

```bash
# 配对第一台可见的空调
midea-ble-mqtt pair

# 成功后设备会写入 ~/.midea-ble-go/known_devices.json（与 CLI 共享）
# 也可通过 HTTP 端点配对：
curl -X POST http://127.0.0.1:9099/pair -d '{"name":"客厅"}'
```

## 配置文件

`/etc/midea-ble-mqtt.yaml`（路径可用 `--config` 或环境变量 `MIDEA_BLE_MQTT_CONFIG` 覆盖）：

```yaml
mqtt:
  broker: tcp://192.168.1.10:1883    # MQTT broker 地址
  client_id: midea-ble-mqtt          # 默认 "midea-ble-mqtt"
  user: ""                           # 可选用户名
  pass: ""                           # 可选密码
  discovery_prefix: homeassistant    # HA 发现前缀，默认 "homeassistant"
  availability_topic: midea-ble-mqtt/status  # 可用性主题

defaults:
  keepalive: 30s          # 保活查询间隔（0 = 不保活）
  op_timeout: 30s         # 单次操作超时
  max_reconnect: 3        # 单次操作内重连次数
  poll_interval: 60s      # 状态轮询间隔（漂移调和）
  reconnect_min: 2s       # 重连退避起始
  reconnect_max: 5m       # 重连退避封顶

devices:
  - sn: "12345678AC0001"  # 配对时获得的 14 位 SN
    name: "客厅"
    poll_interval: 30s    # 可覆盖默认值
  - sn: "12345678AC0002"
    name: "卧室"

# registry:
#   path: /var/lib/midea-ble-go/known_devices.json  # 默认 ~/.midea-ble-go/

health:
  bind: "127.0.0.1:9099"  # HTTP 健康/控制端点
```

> **提示**：如果 `devices:` 段留空，守护进程会自动加载注册表中所有已配对设备。

## 运行

```bash
# 前台运行（调试）
make run-mqtt
# 或
midea-ble-mqtt --config /etc/midea-ble-mqtt.yaml --debug

# systemd 服务
sudo cp systemd/midea-ble-mqtt.service /etc/systemd/system/
sudo useradd -r midea 2>/dev/null || true
sudo install -m 0755 build/midea-ble-mqtt /usr/local/bin/
sudo install -m 0644 midea-ble-mqtt.yaml /etc/
sudo systemctl daemon-reload
sudo systemctl enable --now midea-ble-mqtt
```

## Home Assistant 配置

1. 进入 **设置 → 设备与服务 → 添加集成**。
2. 搜索并添加 **MQTT** 集成，指向你的 broker 地址。
3. 守护进程首次连接 broker 后会自动发布发现消息，HA 会创建：
   - `climate.<name>` — HVAC 模式 / 目标温度 / 风速 / 扫风
   - `switch.<name>_eco` — ECO 节能
   - `switch.<name>_strong` — 强劲
   - `switch.<name>_beep` — 按键蜂鸣
   - `sensor.<name>_in` — 室内温度
   - `sensor.<name>_out` — 室外温度
4. 可选：在 MQTT 集成中设置可用性主题为 `midea-ble-mqtt/status`，服务停机时实体自动
   标记为不可用。

## HTTP 端点

| 路径 | 方法 | 说明 |
|------|------|------|
| `/healthz` | GET | 200 if 已初始化 |
| `/devices` | GET | JSON：所有设备状态 |
| `/pair` | POST | 扫描 + 握手配对第一台（`{"sn":"前缀","name":"名称"}`）|
| `/unpair` | POST | 移除设备（`{"sn":"..."}`）|
| `/reload` | POST | 热重载配置文件 |

```bash
# 示例
curl http://127.0.0.1:9099/devices | jq
curl -X POST http://127.0.0.1:9099/pair -H 'Content-Type: application/json' -d '{"name":"客厅"}'
curl -X POST http://127.0.0.1:9099/reload
```

## 热重载

发送 `SIGHUP` 或 `POST /reload` 即可在不重启的情况下更新设备列表：

```bash
sudo systemctl reload midea-ble-mqtt   # 若 systemd unit 配置了 ExecReload
# 或
kill -HUP $(pgrep midea-ble-mqtt)
```

## 测试

```bash
# 离线测试（含模拟器，无需蓝牙 / broker）
make test

# 集成测试（需真实设备在蓝牙范围内）
MIDEA_BLE_INTEGRATION=1 make test-integration
# 或指定已配对设备
MIDEA_BLE_SN=12345678AC0001 MIDEA_BLE_INTEGRATION=1 go test ./internal/svc/ -run TestIntegrationOpenControl -v -timeout 120s
```

## 故障排查

- **设备不上线**：检查 `GET /devices` 的 `last_error`；确认设备上电、蓝牙范围内、适配器已
  供电（`bluetoothctl show` 的 `Powered: yes`）。
- **HA 实体不出现**：确认 MQTT 集成已添加、broker 地址正确；用 `mosquitto_sub -t
  'homeassistant/#' -v` 观察发现消息。
- **状态不同步**：缩短 `poll_interval`；检查 BLE 链路 RSSI（多台并发时 2.4GHz 拥塞可能
  导致丢包）。
- **"Operation already in progress"**：BlueZ 上一次扫描未正常停止。重启蓝牙服务
  `sudo systemctl restart bluetooth` 后重试。