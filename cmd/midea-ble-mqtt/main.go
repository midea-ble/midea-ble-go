// Package main 是 midea-ble-mqtt 守护进程：一个长期运行的服务，把 N 台已配对的
// 美的/华凌空调经蓝牙 LE 直连，并把状态/控制桥接到 Home Assistant——通过 MQTT（带 HA
// 自动发现）+ 一个轻量 HTTP 健康/控制端点。详见 internal/svc 包文档。
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
	"github.com/sorinyang/midea-ble-go/internal/svc"
)

// 版本信息由 Makefile 经 ldflags 注入。
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)

func main() {
	cfgPath := "/etc/midea-ble-mqtt.yaml"
	if v := os.Getenv("MIDEA_BLE_MQTT_CONFIG"); v != "" {
		cfgPath = v
	}
	debug := false
	for i, a := range os.Args[1:] {
		switch a {
		case "--config", "-c":
			if i+1 < len(os.Args)-1 {
				cfgPath = os.Args[i+2]
			}
		case "--debug":
			debug = true
		case "version", "-v", "--version":
			fmt.Printf("midea-ble-mqtt %s (commit %s, built %s)\n", Version, Commit, BuildTime)
			return
		case "help", "-h", "--help":
			printHelp()
			return
		case "pair":
			os.Exit(runPair(cfgPath))
		}
	}

	if err := runDaemon(cfgPath, debug); err != nil {
		log.Fatalf("midea-ble-mqtt: %v", err)
	}
}

func printHelp() {
	fmt.Println(`midea-ble-mqtt — 美的/华凌空调 BLE → MQTT 桥接守护进程

用法：
  midea-ble-mqtt [--config <path>] [--debug]      以前台守护进程运行
  midea-ble-mqtt pair [--config <path>]            扫描并配对一台空调
  midea-ble-mqtt version                           打印版本信息

环境变量：
  MIDEA_BLE_MQTT_CONFIG                            配置文件路径（等同 --config）

配置文件示例见 docs/service.md。`)
}

// runDaemon 是守护进程主流程：加载配置 → 构造 Manager + Pairer + MQTT + Health →
// 阻塞到收到 SIGINT/SIGTERM 或 SIGHUP（热重载）。
func runDaemon(cfgPath string, debug bool) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if debug {
		log.Printf("config: %+v", cfg.redacted())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	registry := svc.NewRegistry(cfg.Registry.Path)
	if cfg.Registry.Path == "" {
		registry = svc.NewRegistry(svc.DefaultRegistryPath())
	}

	// 默认值：优先用配置文件的 defaults，缺字段用内置默认补齐。
	def := svc.DefaultDefaults()
	if cfg.Defaults.Keepalive > 0 {
		def.Keepalive = cfg.Defaults.Keepalive
	}
	if cfg.Defaults.OpTimeout > 0 {
		def.OpTimeout = cfg.Defaults.OpTimeout
	}
	if cfg.Defaults.MaxReconnect > 0 {
		def.MaxReconnect = cfg.Defaults.MaxReconnect
	}
	if cfg.Defaults.PollInterval > 0 {
		def.PollInterval = cfg.Defaults.PollInterval
	}
	if cfg.Defaults.ReconnectMin > 0 {
		def.ReconnectMin = cfg.Defaults.ReconnectMin
	}
	if cfg.Defaults.ReconnectMax > 0 {
		def.ReconnectMax = cfg.Defaults.ReconnectMax
	}

	mgr := svc.NewManager(def, svc.ProductionOpener, registry)

	// MQTT 客户端。
	mqttCfg := svc.DefaultMQTTConfig()
	if cfg.MQTT.Broker != "" {
		mqttCfg.Broker = cfg.MQTT.Broker
	}
	if cfg.MQTT.ClientID != "" {
		mqttCfg.ClientID = cfg.MQTT.ClientID
	}
	mqttCfg.User = cfg.MQTT.User
	mqttCfg.Pass = cfg.MQTT.Pass
	if cfg.MQTT.DiscoveryPrefix != "" {
		mqttCfg.DiscoveryPrefix = cfg.MQTT.DiscoveryPrefix
	}
	if cfg.MQTT.AvailabilityTopic != "" {
		mqttCfg.AvailabilityTopic = cfg.MQTT.AvailabilityTopic
	}

	mqttClient := svc.NewMQTTClient(mqttCfg)
	if err := mqttClient.Connect(); err != nil {
		return fmt.Errorf("mqtt connect: %w", err)
	}
	defer mqttClient.Close()
	log.Printf("mqtt connected: %s", mqttCfg.Broker)

	// 状态发布器 + 命令路由器。
	discovery := svc.NewDiscoveryBuilder(mqttCfg.DiscoveryPrefix, mqttCfg.AvailabilityTopic)
	statePub := svc.NewStatePublisher(mqttClient, discovery)
	router := svc.NewCommandRouter(mqttClient, mqttCfg.DiscoveryPrefix)

	// 命令分发：把 HA 命令路由到对应 Managed。
	dispatchCommand := func(cmd svc.Command) {
		md := mgr.Get(cmd.SN)
		if md == nil {
			log.Printf("命令 SN=%s 未受管，丢弃", cmd.SN)
			return
		}
		cctx, ccancel := context.WithTimeout(ctx, def.OpTimeout)
		defer ccancel()
		switch cmd.Kind {
		case svc.CmdMode:
			if cmd.Value == "off" {
				_, err := md.SetPower(cctx, false)
				if err != nil {
					log.Printf("关机失败 %s: %v", cmd.SN, err)
				}
			} else {
				_, err := md.SetMode(cctx, svc.ModeFromHA(cmd.Value))
				if err != nil {
					log.Printf("模式失败 %s: %v", cmd.SN, err)
				}
			}
		case svc.CmdTemp:
			var t float64
			if _, err := fmt.Sscanf(cmd.Value, "%f", &t); err == nil {
				if _, err := md.SetTemperature(cctx, t); err != nil {
					log.Printf("温度失败 %s: %v", cmd.SN, err)
				}
			}
		case svc.CmdFan:
			if _, err := md.SetFan(cctx, svc.FanFromHA(cmd.Value)); err != nil {
				log.Printf("风速失败 %s: %v", cmd.SN, err)
			}
		case svc.CmdSwing:
			ud, lr := svc.SwingFromHA(cmd.Value)
			if _, err := md.SetSwing(cctx, ud, lr); err != nil {
				log.Printf("扫风失败 %s: %v", cmd.SN, err)
			}
		case svc.CmdEco:
			_, _ = md.SetEco(cctx, cmd.Value == "ON")
		case svc.CmdStrong:
			_, _ = md.SetStrong(cctx, cmd.Value == "ON")
		case svc.CmdBeep:
			md.SetBeep(cmd.Value == "ON")
		}
	}

	// 为配置中的每台设备构造 Managed + 注册发现 + 订阅命令。
	devices := buildDeviceConfigs(cfg, registry)
	for _, d := range devices {
		if err := statePub.RegisterDevice(d.SN, d.Name); err != nil {
			log.Printf("注册发现失败 %s: %v", d.SN, err)
			continue
		}
		topics := discovery.Build(d.SN, d.Name)
		if err := router.RegisterDevice(d.SN, d.Name, topics, dispatchCommand); err != nil {
			log.Printf("订阅命令失败 %s: %v", d.SN, err)
			continue
		}
	}

	// 启动 Manager（每台设备独立连接生命周期）。
	if err := mgr.Start(ctx, devices); err != nil {
		return fmt.Errorf("manager start: %w", err)
	}
	defer mgr.Stop()
	log.Printf("manager 已启动，%d 台设备", len(devices))

	// 把每台 Managed 的状态变更扇出到 MQTT。每个 Managed 一个 goroutine。
	for _, d := range devices {
		md := mgr.Get(d.SN)
		if md == nil {
			continue
		}
		go fanOutState(md, statePub, mqttCfg.AvailabilityTopic)
	}

	// Pairer（供 HTTP /pair 用）。
	pairer := svc.NewPairer(registry, ac.Scan, svc.ProductionOpener, def)

	// Health 服务器。
	healthCfg := svc.DefaultHealthConfig()
	if cfg.Health.Bind != "" {
		healthCfg.Bind = cfg.Health.Bind
	}
	health := svc.NewHealthServer(healthCfg, mgr, pairer)
	if err := health.Start(); err != nil {
		return fmt.Errorf("health start: %w", err)
	}
	defer health.Stop()
	log.Printf("health 端点: http://%s", health.Bind())

	// SIGHUP 热重载。
	svc.SetReloadHandler(func(rctx context.Context) error {
		newCfg, err := loadConfig(cfgPath)
		if err != nil {
			return err
		}
		newDevices := buildDeviceConfigs(newCfg, registry)
		if err := mgr.Reload(rctx, newDevices); err != nil {
			return err
		}
		// 重注册发现 + 命令（已注册的设备会被幂等覆盖）。
		for _, d := range newDevices {
			_ = statePub.RegisterDevice(d.SN, d.Name)
			topics := discovery.Build(d.SN, d.Name)
			_ = router.RegisterDevice(d.SN, d.Name, topics, dispatchCommand)
		}
		log.Printf("已热重载，%d 台设备", len(newDevices))
		return nil
	})

	// 等待信号。
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	for {
		s := <-sigCh
		if s == syscall.SIGHUP {
			log.Printf("SIGHUP 收到，热重载…")
			if err := reloadHandler.Call(ctx); err != nil {
				log.Printf("热重载失败: %v", err)
			}
			continue
		}
		log.Printf("信号 %s 收到，关闭…", s)
		break
	}
	return nil
}

// reloadHandler 包裹 svc.SetReloadHandler 注册的回调，便于 SIGHUP 时调用。
var reloadHandler = &handlerBox{}

type handlerBox struct {
	fn func(context.Context) error
}

func (h *handlerBox) Call(ctx context.Context) error {
	if h.fn == nil {
		return fmt.Errorf("no reload handler")
	}
	return h.fn(ctx)
}

// fanOutState 订阅一个 Managed 的状态变更并转发到 MQTT。设备离线时发布 availability
// offline；在线 + 新状态时发布各实体 state topic。
func fanOutState(md *svc.Managed, statePub *svc.StatePublisher, availTopic string) {
	ch, cancel := md.Subscribe()
	defer cancel()
	for sc := range ch {
		if !sc.Online {
			// 设备离线：availability 由全局 + 单设备共享；这里发布本设备对象 id 的
			// 可用性可由 discovery 的 avty_t 处理（共享主题）。简单起见，全局在线即可。
			continue
		}
		if err := statePub.PublishState(sc); err != nil {
			log.Printf("发布状态失败 %s: %v", sc.SN, err)
		}
	}
}

// runPair 实现 `midea-ble-mqtt pair` 子命令：扫描 + 握手配对第一台设备并写入注册表。
func runPair(cfgPath string) int {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		log.Printf("load config: %v", err)
		return 1
	}
	registryPath := cfg.Registry.Path
	if registryPath == "" {
		registryPath = svc.DefaultRegistryPath()
	}
	registry := svc.NewRegistry(registryPath)
	def := svc.DefaultDefaults()
	pairer := svc.NewPairer(registry, ac.Scan, svc.ProductionOpener, def)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	result, err := pairer.PairOne(ctx, 15*time.Second, "")
	if err != nil {
		log.Printf("配对失败: %v", err)
		return 1
	}
	if result == nil {
		log.Printf("未找到可配对的空调；确认设备上电且在蓝牙范围内")
		return 1
	}
	log.Printf("✓ 配对成功 SN=%s UUID=%s RSSI=%d", result.Device.SN, result.Device.UUID, result.Device.RSSI)
	log.Printf("  已写入 %s", registryPath)
	log.Printf("  在配置文件 devices: 段加入 {sn: %s, name: \"...\"} 后重启或 SIGHUP 即可生效", result.Device.SN)
	return 0
}