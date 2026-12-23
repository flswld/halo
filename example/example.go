package example

import (
	"bytes"
	"context"
	"net"
	"sync/atomic"
	"time"

	"github.com/flswld/halo/cpu"
	"github.com/flswld/halo/dpdk"
	"github.com/flswld/halo/engine"
	"github.com/flswld/halo/logger"
	"github.com/flswld/halo/mem"
	"github.com/flswld/halo/p2p"
	"github.com/flswld/halo/pcap"
	"github.com/flswld/halo/protocol"
	"github.com/flswld/halo/protocol/kcp"
	"github.com/flswld/halo/protocol/tcp"
)

// DirectDpdk 直接使用 DPDK 收发网络报文
func DirectDpdk() {
	// 启动dpdk
	dpdk.Run(&dpdk.Config{
		DpdkCpuCoreList: []int{0, 1, 2, 3, 4, 5, 6, 7, 8}, // dpdk使用的核心编号列表 主线程第一个核心 每个网卡队列收发各一个核心
		DpdkMemChanNum:  4,                                // dpdk内存通道数
		PortIdList:      []int{0, 1},                      // 使用的网卡id列表
		QueueNum:        2,                                // 启用的网卡队列数
		RingBufferSize:  128 * mem.MB,                     // 环状缓冲区大小
		EalArgs:         nil,                              // 追加的EAL参数列表
		StatsLog:        true,                             // 收发包统计日志
		DebugLog:        false,                            // 收发包调试日志
		IdleSleep:       false,                            // 空闲睡眠 降低cpu占用
		SingleCore:      false,                            // 单核模式 只使用cpu0
		KniEnable:       false,                            // 开启kni内核网卡
		RxChecksum:      true,                             // 开启接收硬件校验和
		TxChecksum:      true,                             // 开启发送硬件校验和
		TxOnly:          false,                            // 仅启动网卡发包工作线程
	})

	// 通过EthQueueRxPkt和EthQueueTxPkt方法发送接收原始以太网报文
	var exit atomic.Bool
	forward := func(core int, rxPort int, txPort int, queue int) {
		cpu.BindCpuCore(core)
		for {
			if exit.Load() {
				break
			}
			pkt := dpdk.EthQueueRxPkt(rxPort, queue)
			if pkt == nil {
				continue
			}
			dpdk.EthQueueTxPkt(txPort, queue, pkt)
		}
	}
	go forward(9, 0, 1, 0)
	go forward(10, 0, 1, 1)
	go forward(11, 1, 0, 0)
	go forward(12, 1, 0, 1)
	time.Sleep(time.Minute)
	exit.Store(true)
	time.Sleep(time.Second)

	// 停止dpdk
	dpdk.Exit()
}

// EthernetRouter 以太网路由器
func EthernetRouter() {
	logger.InitLogger(nil)
	defer logger.CloseLogger()

	// 启动dpdk
	dpdk.DefaultLogWriter = new(logger.LogWriter)
	dpdk.Run(&dpdk.Config{
		DpdkCpuCoreList: nil,
		DpdkMemChanNum:  1,
		PortIdList:      []int{0, 1},
		QueueNum:        1,
		RingBufferSize:  128 * mem.MB,
		EalArgs:         []string{"--vdev=net_af_packet0,iface=eth0", "--vdev=net_af_packet1,iface=wlan0"},
		StatsLog:        true,
		DebugLog:        false,
		IdleSleep:       true,
		SingleCore:      true,
		KniEnable:       true,
	})

	// 初始化路由器
	engine.DefaultLogWriter = new(logger.LogWriter)
	r, err := engine.InitRouter(&engine.RouterConfig{
		DebugLog:      false,      // 调试日志
		StaticMemSize: 8 * mem.MB, // 静态内存大小
		// IPv6 透传
		Ipv6Passthrough: engine.Ipv6PassthroughConfig{
			WanNetIf: "", // WAN 接口名称
			LanNetIf: "", // LAN 接口名称
		},
		// 网卡列表
		NetIfList: []*engine.NetIfConfig{
			{
				Name:        "wan0",                 // 网卡名
				MacAddr:     "AA:AA:AA:AA:AA:AA",    // mac地址
				IpAddr:      "192.168.100.100",      // ip地址
				NetworkMask: "255.255.255.0",        // 子网掩码
				Gateway:     "192.168.100.1",        // 网关地址
				NatEnable:   true,                   // 开启网络地址转换
				NatType:     engine.NatTypeFullCone, // 网络地址转换类型
				// 网络地址转换端口映射表
				NatPortMappingList: []*engine.NatPortMappingEntryConfig{
					{
						WanPort:       22,                     // wan口端口
						LanHostIpAddr: "192.168.111.222",      // lan口主机ip地址
						LanHostPort:   22,                     // lan口主机端口
						Ipv4HeadProto: protocol.IPH_PROTO_TCP, // ip头部协议
					},
				},
				DnsServerAddr:    "",                                              // dns服务器地址
				DhcpServerEnable: false,                                           // 开启dhcp服务器
				DhcpClientEnable: false,                                           // 开启dhcp客户端
				EthRxFunc:        func() (pkt []byte) { return dpdk.EthRxPkt(0) }, // 网卡收包方法
				EthTxFunc:        func(pkt []byte) { dpdk.EthTxPkt(0, pkt) },      // 网卡发包方法
				BindCpuCore:      0,                                               // 绑定的cpu核心
			},
			{
				Name:             "wan1",
				MacAddr:          "AA:AA:AA:AA:AA:BB",
				NatEnable:        true,
				NatType:          engine.NatTypeFullCone,
				DhcpClientEnable: true,
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(1)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(1, pkt)
				},
			},
			{
				Name:             "lan0",
				MacAddr:          "AA:AA:AA:AA:AA:CC",
				IpAddr:           "192.168.111.1",
				NetworkMask:      "255.255.255.0",
				DnsServerAddr:    "223.5.5.5",
				DhcpServerEnable: true,
				EthRxFunc: func() (pkt []byte) {
					return dpdk.KniRxPkt()
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.KniTxPkt(pkt)
				},
			},
		},
		// 静态路由列表
		RouteList: []*engine.RouteEntryConfig{
			{
				DstIpAddr:   "114.114.114.114", // 目的ip地址
				NetworkMask: "255.255.255.255", // 网络掩码
				NextHop:     "192.168.100.1",   // 下一跳
				NetIf:       "wan0",            // 出接口
			},
		},
	})
	if err != nil {
		panic(err)
	}

	// 启动路由器
	r.RunRouter()

	r.Ipv4PktFwdHook = func(raw []byte, dir int) (drop bool, mod []byte) {
		ipv4, err := protocol.ParseIpv4Pkt(raw)
		if err == nil {
			logger.Debug("[IPV4 ROUTE FWD] src: %v -> dst: %v, len: %v", ipv4.SrcAddr, ipv4.DstAddr, len(ipv4.Payload))
		}
		return false, raw
	}

	time.Sleep(time.Minute)

	// 停止路由器
	r.StopRouter()

	// 停止dpdk
	dpdk.Exit()
}

// EthernetSwitch 以太网交换机
func EthernetSwitch() {
	// 启动dpdk
	dpdk.Run(&dpdk.Config{
		PortIdList: []int{0, 1, 2, 3},
		StatsLog:   true,
		IdleSleep:  true,
		SingleCore: true,
	})

	// 初始化交换机
	s, err := engine.InitSwitch(&engine.SwitchConfig{
		// 端口列表
		SwitchPortList: []*engine.SwitchPortConfig{
			{
				Name:        "port0",                                         // 端口名
				EthRxFunc:   func() (pkt []byte) { return dpdk.EthRxPkt(0) }, // 端口收包方法
				EthTxFunc:   func(pkt []byte) { dpdk.EthTxPkt(0, pkt) },      // 端口发包方法
				VlanId:      1,                                               // vlan号
				BindCpuCore: 0,                                               // 绑定的cpu核心
			},
			{
				Name:      "port1",
				EthRxFunc: func() (pkt []byte) { return dpdk.EthRxPkt(1) },
				EthTxFunc: func(pkt []byte) { dpdk.EthTxPkt(1, pkt) },
				VlanId:    1,
			},
			{
				Name:      "port2",
				EthRxFunc: func() (pkt []byte) { return dpdk.EthRxPkt(2) },
				EthTxFunc: func(pkt []byte) { dpdk.EthTxPkt(2, pkt) },
				VlanId:    2,
			},
			{
				Name:      "port3",
				EthRxFunc: func() (pkt []byte) { return dpdk.EthRxPkt(3) },
				EthTxFunc: func(pkt []byte) { dpdk.EthTxPkt(3, pkt) },
				VlanId:    2,
			},
		},
		StaticMemSize: 8 * mem.MB, // 静态内存大小
	})
	if err != nil {
		panic(err)
	}

	// 启动交换机
	s.RunSwitch()

	time.Sleep(time.Minute)

	// 停止交换机
	s.StopSwitch()

	// 停止dpdk
	dpdk.Exit()
}

// EthernetRouterSwitch 以太网路由交换机
func EthernetRouterSwitch() {
	// 启动dpdk
	dpdk.Run(&dpdk.Config{
		PortIdList: []int{0, 1, 2},
		StatsLog:   true,
		IdleSleep:  true,
		SingleCore: true,
	})

	wireS2R := engine.NewWire(true)
	wireR2S := engine.NewWire(true)

	// 初始化路由器
	r, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{
			{
				Name:             "wan0",
				MacAddr:          "AA:AA:AA:AA:AA:AA",
				NatEnable:        true,
				NatType:          engine.NatTypeFullCone,
				DhcpClientEnable: true,
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(0)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(0, pkt)
				},
			},
			{
				Name:             "lan0",
				MacAddr:          "AA:AA:AA:AA:AA:BB",
				IpAddr:           "192.168.111.1",
				NetworkMask:      "255.255.255.0",
				DhcpServerEnable: true,
				EthRxFunc:        wireS2R.Rx,
				EthTxFunc:        wireR2S.Tx,
			},
		},
	})
	if err != nil {
		panic(err)
	}

	// 初始化交换机
	s, err := engine.InitSwitch(&engine.SwitchConfig{
		SwitchPortList: []*engine.SwitchPortConfig{
			{
				Name:      "switch_port_lan",
				EthRxFunc: wireR2S.Rx,
				EthTxFunc: wireS2R.Tx,
				VlanId:    1,
			},
			{
				Name: "switch_port_1",
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(1)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(1, pkt)
				},
				VlanId: 1,
			},
			{
				Name: "switch_port_2",
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(2)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(2, pkt)
				},
				VlanId: 1,
			},
		},
	})
	if err != nil {
		panic(err)
	}

	// 启动路由器
	r.RunRouter()
	// 启动交换机
	s.RunSwitch()

	time.Sleep(time.Minute)

	// 停止路由器
	r.StopRouter()
	// 停止交换机
	s.StopSwitch()

	wireS2R.Destroy()
	wireR2S.Destroy()

	// 停止dpdk
	dpdk.Exit()
}

// DDoS 压力测试
func DDoS() {
	// 启动dpdk
	dpdk.Run(&dpdk.Config{
		DpdkCpuCoreList: []int{0, 1, 2, 3, 4},
		DpdkMemChanNum:  2,
		PortIdList:      []int{0},
		QueueNum:        2,
		StatsLog:        true,
	})

	var icmpReqPkt []byte = nil

	// 初始化路由器
	r, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{
			{
				Name:        "eth0",
				MacAddr:     "AA:AA:AA:AA:AA:AA",
				IpAddr:      "192.168.100.100",
				NetworkMask: "255.255.255.0",
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(0)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(0, pkt)
					if len(pkt) == 74 {
						icmpReqPkt = pkt
					}
				},
				BindCpuCore: 5,
			},
		},
		RouteList: []*engine.RouteEntryConfig{
			{
				DstIpAddr:   "0.0.0.0",
				NetworkMask: "0.0.0.0",
				NextHop:     "192.168.100.1",
				NetIf:       "eth0",
			},
		},
	})
	if err != nil {
		panic(err)
	}

	// 启动路由器
	r.RunRouter()

	// 一分钟icmp洪水攻击
	for {
		ok := r.GetNetIf("eth0").TxIcmp(protocol.ICMP_DEFAULT_PAYLOAD, protocol.ICMP_REQUEST, []byte{0x00, 0x01}, 1, protocol.Ipv4Addr{192, 168, 100, 1})
		if ok {
			break
		}
		time.Sleep(time.Second)
	}
	var exit atomic.Bool
	go func() {
		cpu.BindCpuCore(6)
		for {
			if exit.Load() {
				break
			}
			dpdk.EthQueueTxPkt(0, 0, icmpReqPkt)
		}
	}()
	go func() {
		cpu.BindCpuCore(7)
		for {
			if exit.Load() {
				break
			}
			dpdk.EthQueueTxPkt(0, 1, icmpReqPkt)
		}
	}()
	time.Sleep(time.Minute)
	exit.Store(true)
	time.Sleep(time.Second)

	// 停止路由器
	r.StopRouter()

	// 停止dpdk
	dpdk.Exit()
}

// P2PDiscoveryServer 演示根据监听地址启动 IPv4 或 IPv6 无状态公网端点发现服务
func P2PDiscoveryServer(ctx context.Context, listenAddr *net.UDPAddr) error {
	network := "udp4"
	if listenAddr != nil && listenAddr.IP.To16() != nil && listenAddr.IP.To4() == nil {
		network = "udp6"
	}
	conn, err := net.ListenUDP(network, listenAddr)
	if err != nil {
		return err
	}
	defer conn.Close()
	return p2p.ServeDiscovery(ctx, conn)
}

// P2PHolePunching 演示 IPv4 公网端点发现、UDP 打洞和 KCP 直连衔接
func P2PHolePunching() {
	logger.InitLogger(nil)
	defer logger.CloseLogger()

	// 双方通过可信应用层信令约定相同的组合会话标识
	const conv = uint64(0x0102030405060708)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	udpConn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		panic(err)
	}
	defer udpConn.Close()

	// 公网服务器在该端点使用 p2p.ServeDiscovery 提供无状态发现服务
	discoveryServer := &net.UDPAddr{IP: net.IPv4(203, 0, 113, 1), Port: 30000}
	localPublicEndpoint, err := p2p.DiscoverEndpoint(ctx, udpConn, discoveryServer)
	if err != nil {
		panic(err)
	}
	logger.Debug("p2p local public endpoint: %v", localPublicEndpoint)

	// 通过可信应用层信令发布 localPublicEndpoint 并取得对端同一轮的公网端点
	remotePublicEndpoint := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 2), Port: 40000}
	actualRemoteEndpoint, err := p2p.Punch(ctx, udpConn, conv, remotePublicEndpoint)
	if err != nil {
		panic(err)
	}

	conn, err := kcp.NewP2PConn(ctx, conv, actualRemoteEndpoint, udpConn)
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	conn.SetNoDelay(1, 20, 2, 1)

	// 远端地址变更默认开启 应用层验证对端身份后可按需固定当前端点
	// conn.SetRemoteAddrChange(false)
	if _, err = conn.Write([]byte("hello p2p")); err != nil {
		panic(err)
	}
	time.Sleep(time.Minute)
}

// P2PIPv6HolePunching 演示 IPv6 公网端点发现、防火墙穿透和 KCP 直连衔接
func P2PIPv6HolePunching() {
	logger.InitLogger(nil)
	defer logger.CloseLogger()

	// 双方通过可信应用层信令约定相同的组合会话标识
	const conv = uint64(0x0102030405060708)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 实际使用时替换为本机选定的全局单播 IPv6 地址
	localIPv6 := net.ParseIP("2001:db8::1")
	udpConn, err := net.ListenUDP("udp6", &net.UDPAddr{IP: localIPv6})
	if err != nil {
		panic(err)
	}
	defer udpConn.Close()

	// IPv6 没有地址转换时也可以跳过发现并直接交换本地全局单播端点
	discoveryServer := &net.UDPAddr{IP: net.ParseIP("2001:db8::100"), Port: 30000}
	localEndpoint, err := p2p.DiscoverEndpoint(ctx, udpConn, discoveryServer)
	if err != nil {
		panic(err)
	}
	logger.Debug("p2p discovered IPv6 endpoint: %v", localEndpoint)

	// 通过可信应用层信令发布 localEndpoint 并取得对端 IPv6 端点
	remoteEndpoint := &net.UDPAddr{IP: net.ParseIP("2001:db8::2"), Port: 40000}
	actualRemoteEndpoint, err := p2p.Punch(ctx, udpConn, conv, remoteEndpoint)
	if err != nil {
		panic(err)
	}

	conn, err := kcp.NewP2PConn(ctx, conv, actualRemoteEndpoint, udpConn)
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	conn.SetNoDelay(1, 20, 2, 1)
	if _, err = conn.Write([]byte("hello ipv6 p2p")); err != nil {
		panic(err)
	}
	time.Sleep(time.Minute)
}

// KcpServerClient 演示 KCP 协议栈的服务端和客户端
func KcpServerClient() {
	logger.InitLogger(nil)
	defer logger.CloseLogger()

	// 启动dpdk
	dpdk.Run(&dpdk.Config{
		PortIdList: []int{0, 1},
		StatsLog:   true,
		IdleSleep:  true,
		SingleCore: true,
	})

	// 初始化路由器
	r1, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{
			{
				Name:        "eth0",
				MacAddr:     "AA:AA:AA:AA:AA:AA",
				IpAddr:      "192.168.100.100",
				NetworkMask: "255.255.255.0",
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(0)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(0, pkt)
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	r2, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{
			{
				Name:        "eth0",
				MacAddr:     "AA:AA:AA:AA:AA:BB",
				IpAddr:      "192.168.100.200",
				NetworkMask: "255.255.255.0",
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(1)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(1, pkt)
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}

	// 路由器启动前分别注册服务端和客户端的 UDP 回调
	serverIf := r1.GetNetIf("eth0")
	serverAddr := kcp.ChanConnAddr{Ip: protocol.IpAddrToU(serverIf.IpAddr), Port: 22222}
	server, err := kcp.NewChanConn(serverAddr, 1024, 1024)
	if err != nil {
		panic(err)
	}
	serverIf.RecvUdp(serverAddr.Port, func(session engine.UdpSession, payload []byte) {
		// 接收缓冲区会复用 入队前复制 队列满时丢包
		_ = server.Input(kcp.ChanConnMsg{
			Addr: kcp.ChanConnAddr{Ip: session.RemoteIp, Port: session.RemotePort},
			Pkt:  bytes.Clone(payload),
		})
	})

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		for {
			msg, err := server.Output()
			if err != nil {
				return
			}
			serverIf.SendUdp(serverAddr.Port, engine.UdpSession{
				RemoteIp:   msg.Addr.Ip,
				RemotePort: msg.Addr.Port,
			}, msg.Pkt)
		}
	}()

	clientIf := r2.GetNetIf("eth0")
	clientAddr := kcp.ChanConnAddr{Ip: protocol.IpAddrToU(clientIf.IpAddr), Port: 33333}
	client, err := kcp.NewChanConn(clientAddr, 1024, 1024)
	if err != nil {
		panic(err)
	}
	clientIf.RecvUdp(clientAddr.Port, func(session engine.UdpSession, payload []byte) {
		// 接收缓冲区会复用 入队前复制 队列满时丢包
		_ = client.Input(kcp.ChanConnMsg{
			Addr: kcp.ChanConnAddr{Ip: session.RemoteIp, Port: session.RemotePort},
			Pkt:  bytes.Clone(payload),
		})
	})

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		for {
			msg, err := client.Output()
			if err != nil {
				return
			}
			clientIf.SendUdp(clientAddr.Port, engine.UdpSession{
				RemoteIp:   msg.Addr.Ip,
				RemotePort: msg.Addr.Port,
			}, msg.Pkt)
		}
	}()

	// 启动路由器
	r1.RunRouter()
	r2.RunRouter()

	r2.GetNetIf("eth0").Ping(protocol.Ipv4Addr{192, 168, 100, 100}, 1)

	kcpServer := func() {
		listener, err := kcp.ListenChanConn(server)
		if err != nil {
			return
		}
		defer listener.Close()
		conn, err := listener.AcceptKCP()
		if err != nil {
			return
		}
		conn.SetACKNoDelay(true)
		conn.SetWriteDelay(false)
		conn.SetWindowSize(256, 256)
		conn.SetMtu(1200)
		conn.SetNoDelay(1, 20, 1, 1)
		for {
			buf := make([]byte, 1472)
			size, err := conn.Read(buf)
			if err != nil {
				break
			}
			buf = buf[:size]
			logger.Debug("kcp server recv data: %02x", buf)
			_, err = conn.Write([]byte{0x01, 0x23, 0xcd, 0xef})
			if err != nil {
				break
			}
		}
		_ = conn.Close()
	}

	kcpClient := func() {
		conn, err := kcp.DialChanConn(client, serverAddr)
		if err != nil {
			_ = client.Close()
			return
		}
		conn.SetACKNoDelay(true)
		conn.SetWriteDelay(false)
		conn.SetWindowSize(256, 256)
		conn.SetMtu(1200)
		conn.SetNoDelay(1, 20, 1, 1)
		for i := 0; i < 30; i++ {
			time.Sleep(time.Second)
			_, err = conn.Write([]byte{0x45, 0x67, 0x89, 0xab})
			if err != nil {
				break
			}
			buf := make([]byte, 1472)
			size, err := conn.Read(buf)
			if err != nil {
				break
			}
			buf = buf[:size]
			logger.Debug("kcp client recv data: %02x", buf)
		}
		_ = conn.Close()
	}

	// kcp协议栈测试
	go kcpServer()
	time.Sleep(time.Second)
	go kcpClient()
	time.Sleep(time.Minute)

	// 等待发包协程退出后再停止路由器
	_ = client.Close()
	_ = server.Close()
	<-clientDone
	<-serverDone
	r1.StopRouter()
	r2.StopRouter()

	// 停止dpdk
	dpdk.Exit()
}

// TcpServerClient 演示 TCP 服务端与客户端
func TcpServerClient() {
	logger.InitLogger(nil)
	defer logger.CloseLogger()

	// 启动dpdk
	protocol.CheckSumEnable = true
	dpdk.Run(&dpdk.Config{
		PortIdList: []int{0, 1},
		StatsLog:   true,
		IdleSleep:  true,
		SingleCore: true,
	})

	// 初始化路由器
	r1, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{{
			Name:        "eth0",
			MacAddr:     "02:00:00:00:00:01",
			IpAddr:      "192.0.2.1",
			NetworkMask: "255.255.255.0",
			BindCpuCore: -1,
			EthRxFunc:   func() []byte { return dpdk.EthRxPkt(0) },
			EthTxFunc:   func(pkt []byte) { dpdk.EthTxPkt(0, pkt) },
		}},
	})
	if err != nil {
		panic(err)
	}
	r2, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{{
			Name:        "eth0",
			MacAddr:     "02:00:00:00:00:02",
			IpAddr:      "192.0.2.2",
			NetworkMask: "255.255.255.0",
			BindCpuCore: -1,
			EthRxFunc:   func() []byte { return dpdk.EthRxPkt(1) },
			EthTxFunc:   func(pkt []byte) { dpdk.EthTxPkt(1, pkt) },
		}},
	})
	if err != nil {
		panic(err)
	}
	serverIf, clientIf := r1.GetNetIf("eth0"), r2.GetNetIf("eth0")

	server, err := tcp.NewStack()
	if err != nil {
		panic(err)
	}
	server.SetOutput(func(p tcp.Packet) bool {
		return serverIf.SendTcp(p.Addr.DstAddr, p.Data)
	})
	serverIf.RecvTcp(22222, func(remoteIp protocol.Ipv4Addr, raw []byte) {
		_ = server.Input(tcp.Packet{
			Addr: protocol.Ipv4AddrPair{SrcAddr: remoteIp, DstAddr: serverIf.IpAddr},
			Data: raw,
		})
	})

	client, err := tcp.NewStack()
	if err != nil {
		panic(err)
	}
	client.SetOutput(func(p tcp.Packet) bool {
		return clientIf.SendTcp(p.Addr.DstAddr, p.Data)
	})
	clientIf.RecvTcp(33333, func(remoteIp protocol.Ipv4Addr, raw []byte) {
		_ = client.Input(tcp.Packet{
			Addr: protocol.Ipv4AddrPair{SrcAddr: remoteIp, DstAddr: clientIf.IpAddr},
			Data: raw,
		})
	})

	// 启动路由器
	r1.RunRouter()
	r2.RunRouter()

	listener, err := server.Listen(tcp.Addr{Ip: serverIf.IpAddr, Port: 22222})
	if err != nil {
		panic(err)
	}
	conn, err := client.Dial(tcp.Addr{Ip: serverIf.IpAddr, Port: 22222}, tcp.Addr{Ip: clientIf.IpAddr, Port: 33333})
	if err != nil {
		panic(err)
	}
	peer, err := listener.Accept()
	if err != nil {
		panic(err)
	}

	msg := []byte("halo tcp")
	_, err = conn.Write(msg)
	if err != nil {
		panic(err)
	}
	buf := make([]byte, len(msg))
	_, err = peer.Read(buf)
	if err != nil {
		panic(err)
	}
	logger.Debug("tcp client recv data: %s", buf)

	_ = peer.Close()
	_ = conn.Close()
	_ = listener.Close()
	_ = client.Close()
	_ = server.Close()

	// 停止路由器
	r2.StopRouter()
	r1.StopRouter()

	// 停止dpdk
	dpdk.Exit()
}

// MagicPacketModifier 演示魔法 HuLuan 改包器
func MagicPacketModifier() {
	// 启动dpdk
	dpdk.Run(&dpdk.Config{
		PortIdList: []int{0, 1},
		StatsLog:   true,
		IdleSleep:  true,
		SingleCore: true,
	})

	// 初始化路由器
	r, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{
			{
				Name:             "wan0",
				MacAddr:          "AA:AA:AA:AA:AA:AA",
				NatEnable:        true,
				NatType:          engine.NatTypeFullCone,
				DhcpClientEnable: true,
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(0)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(0, pkt)
				},
			},
			{
				Name:             "lan0",
				MacAddr:          "AA:AA:AA:AA:AA:BB",
				IpAddr:           "192.168.111.1",
				NetworkMask:      "255.255.255.0",
				DhcpServerEnable: true,
				EthRxFunc: func() (pkt []byte) {
					return dpdk.EthRxPkt(1)
				},
				EthTxFunc: func(pkt []byte) {
					dpdk.EthTxPkt(1, pkt)
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}

	// 启动路由器
	r.RunRouter()

	r.Ipv4PktFwdHook = func(raw []byte, dir int) (drop bool, mod []byte) {
		// 数据包监听回调
		ipv4, err := protocol.ParseIpv4Pkt(raw)
		if err != nil {
			return false, raw
		}
		// 只对UDP包加魔法
		if ipv4.IpHeadProto != protocol.IPH_PROTO_UDP {
			return false, raw
		}
		if len(raw) > 1000 {
			// 超过1000的包直接丢掉
			return true, nil
		} else if len(raw) > 500 {
			// 500-1000的包末尾大部分字节改为0x00
			mod = make([]byte, len(raw))
			for i := len(mod) - 1; i > 100; i-- {
				mod[i] = 0x00
			}
			mod = protocol.ReCalcIpv4CheckSum(mod)
			mod = protocol.ReCalcUdpCheckSum(mod)
			return false, mod
		} else {
			// 500以下的包
			if dir == engine.WanToLan {
				// 对于服务器下行包复制一份延迟一秒后再裁剪一半数据发给客户端
				udp, err := protocol.ParseUdpPkt(ipv4.Payload, protocol.Ipv4AddrPair{SrcAddr: ipv4.SrcAddr, DstAddr: ipv4.DstAddr})
				if err != nil {
					return false, raw
				}
				go func() {
					time.Sleep(time.Second)
					r.GetNetIf("wan0").SendUdpPktByFlow(engine.NatFlowHash{
						RemoteIpAddr:  protocol.IpAddrToU(ipv4.SrcAddr),
						RemotePort:    udp.SrcPort,
						LanHostIpAddr: protocol.IpAddrToU(ipv4.DstAddr),
						LanHostPort:   udp.DstPort,
						Ipv4HeadProto: protocol.IPH_PROTO_UDP,
					}, engine.WanToLan, udp.Payload[:len(udp.Payload)/2])
				}()
			}
			return false, raw
		}
	}

	time.Sleep(time.Minute)

	// 停止路由器
	r.StopRouter()

	// 停止dpdk
	dpdk.Exit()
}

// UsePcapDev 使用 pcap 设备收发网络报文
func UsePcapDev() {
	logger.InitLogger(nil)
	defer logger.CloseLogger()

	// 启动pcap设备
	devList, err := pcap.FindAllDevs()
	if err != nil {
		panic(err)
	}
	devName := ""
	for _, dev := range devList {
		if dev.Description == "Realtek PCIe GbE Family Controller" {
			devName = dev.Name
		}
	}
	if devName == "" {
		panic("dev not found")
	}
	pcapHandle, err := pcap.OpenLive(devName, 65536, true, pcap.BlockForever)
	if err != nil {
		panic(err)
	}
	selfMacAddr, _ := protocol.ParseMacAddr("AA:AA:AA:AA:AA:AA")
	devRxFunc := func() (pkt []byte) {
		data, ci, err := pcapHandle.ReadPacketData()
		_ = ci
		if err != nil {
			logger.Error("pcap handle read packet error: %v", err)
			return nil
		}
		if bytes.Equal(data[6:12], selfMacAddr[:]) {
			return nil
		}
		return data
	}
	devTxFunc := func(pkt []byte) {
		err := pcapHandle.WritePacketData(pkt)
		if err != nil {
			logger.Error("pcap handle write packet error: %v", err)
			return
		}
	}

	// 初始化路由器
	protocol.CheckSumEnable = true
	r, err := engine.InitRouter(&engine.RouterConfig{
		NetIfList: []*engine.NetIfConfig{
			{
				Name:        "eth0",
				MacAddr:     "AA:AA:AA:AA:AA:AA",
				IpAddr:      "192.168.100.100",
				NetworkMask: "255.255.255.0",
				EthRxFunc:   devRxFunc,
				EthTxFunc:   devTxFunc,
			},
		},
		RouteList: []*engine.RouteEntryConfig{
			{
				DstIpAddr:   "0.0.0.0",
				NetworkMask: "0.0.0.0",
				NextHop:     "192.168.100.1",
				NetIf:       "eth0",
			},
		},
	})
	if err != nil {
		panic(err)
	}

	// 启动路由器
	r.RunRouter()

	r.GetNetIf("eth0").Ping(protocol.Ipv4Addr{192, 168, 100, 1}, 3)

	// 停止路由器
	r.StopRouter()

	// 停止pcap设备
	pcapHandle.Close()
}
