package kcp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"time"
)

// ErrChanConnFull 表示接收队列已满 数据报未入队
var ErrChanConnFull = errors.New("kcp: chan conn receive queue full")

// ChanConnAddr 表示 Halo 内存管道的 IPv4 或 IPv6 端点
type ChanConnAddr struct {
	Ip     uint32   // IPv4 地址
	Port   uint16   // 端口
	Ipv6   [16]byte // 按网络字节序保存的 IPv6 地址
	IsIpv6 bool     // 为 true 时使用 Ipv6 否则使用 Ip
}

// Network 返回内存管道网络类型
func (a ChanConnAddr) Network() string {
	return "chan"
}

// NewChanConnAddr 将 UDP 端点转换为管道地址 IPv4 映射地址按 IPv4 处理 不支持 Zone
func NewChanConnAddr(addr *net.UDPAddr) (ChanConnAddr, error) {
	if addr == nil || addr.Port < 0 || addr.Port > 65535 || addr.Zone != "" {
		return ChanConnAddr{}, net.InvalidAddrError("invalid UDP endpoint or unsupported zone")
	}
	if ip := addr.IP.To4(); ip != nil {
		return ChanConnAddr{Ip: binary.BigEndian.Uint32(ip), Port: uint16(addr.Port)}, nil
	}
	if len(addr.IP) != net.IPv6len {
		return ChanConnAddr{}, net.InvalidAddrError("invalid IP address")
	}
	return ChanConnAddr{Ipv6: [16]byte(addr.IP), IsIpv6: true, Port: uint16(addr.Port)}, nil
}

// UDPAddr 返回独立的 UDP 端点
func (a ChanConnAddr) UDPAddr() *net.UDPAddr {
	ip := net.IP(a.Ipv6[:])
	if !a.IsIpv6 {
		ip = make(net.IP, net.IPv4len)
		binary.BigEndian.PutUint32(ip, a.Ip)
	}
	return &net.UDPAddr{IP: ip, Port: int(a.Port)}
}

// String 返回带端口的内存管道地址 IPv6 地址用方括号包围
func (a ChanConnAddr) String() string {
	ip := a.UDPAddr().IP
	host := ip.String()
	if a.IsIpv6 && ip.To4() != nil {
		// 保留 IPv4 映射地址的 IPv6 前缀 避免握手表与 IPv4 端点混用
		host = "::ffff:" + host
	}
	return net.JoinHostPort(host, strconv.Itoa(int(a.Port)))
}

func chanConnAddr(addr net.Addr) (ChanConnAddr, error) {
	switch a := addr.(type) {
	case ChanConnAddr:
		return a, nil
	case *net.UDPAddr:
		return NewChanConnAddr(a)
	default:
		return ChanConnAddr{}, net.InvalidAddrError("expected ChanConnAddr or *net.UDPAddr")
	}
}

// ChanConnMsg 表示 Halo 内存管道中的单个数据报
type ChanConnMsg struct {
	Addr ChanConnAddr // 对端地址
	Pkt  []byte       // 独立持有的数据报 入队后发送方不得修改或复用
}

// ChanConn 通过收发队列实现 net.PacketConn 使用 NewChanConn 创建
type ChanConn struct {
	addr   ChanConnAddr
	rxChan chan ChanConnMsg
	txChan chan ChanConnMsg
	done   chan struct{}

	mu sync.Mutex // 保护截止时间和关闭操作
	rd chanDeadline
	wd chanDeadline
}

// NewChanConn 创建内存管道 rxSize 和 txSize 为非负收发队列容量 零表示无缓冲
func NewChanConn(addr ChanConnAddr, rxSize, txSize int) (*ChanConn, error) {
	if rxSize < 0 || txSize < 0 {
		return nil, errors.New("kcp: negative chan conn queue size")
	}
	return &ChanConn{
		addr:   addr,
		rxChan: make(chan ChanConnMsg, rxSize),
		txChan: make(chan ChanConnMsg, txSize),
		done:   make(chan struct{}),
		rd:     chanDeadline{expired: make(chan struct{})},
		wd:     chanDeadline{expired: make(chan struct{})},
	}, nil
}

func (c *ChanConn) closed() bool {
	select {
	case <-c.done:
		return true
	default:
		return c.done == nil
	}
}

// Input 非阻塞投递来自 msg.Addr 的数据报 成功后管道接管 Pkt
// 队列已满或无缓冲且没有等待读取的协程时返回 ErrChanConnFull
func (c *ChanConn) Input(msg ChanConnMsg) error {
	if c.closed() {
		return net.ErrClosed
	}
	select {
	case c.rxChan <- msg:
		return nil
	default:
		return ErrChanConnFull
	}
}

// Output 取出发往 Addr 的数据报 关闭后取完已入队的数据报再返回 net.ErrClosed
func (c *ChanConn) Output() (ChanConnMsg, error) {
	select {
	case msg := <-c.txChan:
		return msg, nil
	case <-c.done:
		select {
		case msg := <-c.txChan:
			return msg, nil
		default:
			return ChanConnMsg{}, net.ErrClosed
		}
	}
}

// stop 让会话退出时能停止收包 无需关闭调用方持有的管道
func (c *ChanConn) readPacket(stop <-chan struct{}) (ChanConnMsg, error) {
	expired, err := c.deadlineSignal(&c.rd, stop)
	if err != nil {
		return ChanConnMsg{}, err
	}
	select {
	case msg := <-c.rxChan:
		return msg, nil
	case <-expired:
		return ChanConnMsg{}, os.ErrDeadlineExceeded
	case <-c.done:
		return ChanConnMsg{}, net.ErrClosed
	case <-stop:
		return ChanConnMsg{}, net.ErrClosed
	}
}

// ReadPacket 读取完整数据报并取得 Pkt 所有权 返回的源地址为 ChanConnAddr
func (c *ChanConn) ReadPacket() ([]byte, net.Addr, error) {
	msg, err := c.readPacket(nil)
	if err != nil {
		return nil, nil, err
	}
	return msg.Pkt, msg.Addr, nil
}

// ReadFrom 复制一个数据报并返回 *net.UDPAddr 缓冲区不足时丢弃剩余部分并返回 io.ErrShortBuffer
func (c *ChanConn) ReadFrom(p []byte) (int, net.Addr, error) {
	msg, err := c.readPacket(nil)
	if err != nil {
		return 0, nil, err
	}
	n := copy(p, msg.Pkt)
	if n < len(msg.Pkt) {
		err = io.ErrShortBuffer
	}
	return n, msg.Addr.UDPAddr(), err
}

// WriteTo 复制数据报后发送到 ChanConnAddr 或 *net.UDPAddr
func (c *ChanConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	return c.writeTo(p, addr, nil)
}

func (c *ChanConn) writeTo(p []byte, addr net.Addr, stop <-chan struct{}) (int, error) {
	to, err := chanConnAddr(addr)
	if err != nil {
		return 0, err
	}
	expired, err := c.deadlineSignal(&c.wd, nil)
	if err != nil {
		return 0, err
	}
	msg := ChanConnMsg{Addr: to, Pkt: bytes.Clone(p)}
	// 会话关闭时仍尽量发出 FIN 和待发送数据 队列满时不再等待
	select {
	case c.txChan <- msg:
		return len(p), nil
	default:
	}
	select {
	case c.txChan <- msg:
		return len(p), nil
	case <-expired:
		return 0, os.ErrDeadlineExceeded
	case <-c.done:
		return 0, net.ErrClosed
	case <-stop:
		return 0, net.ErrClosed
	}
}

// Close 唤醒阻塞的收发操作 不关闭仍可能被并发写入的数据通道
func (c *ChanConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed() {
		return net.ErrClosed
	}
	close(c.done)
	c.rd.stop()
	c.wd.stop()
	return nil
}

// LocalAddr 返回本地端点的 *net.UDPAddr 副本
func (c *ChanConn) LocalAddr() net.Addr {
	return c.addr.UDPAddr()
}

// 同一方向的等待者共享超时信号 修改尚未到期的截止时间时保留原通道
type chanDeadline struct {
	timer   *time.Timer
	expired chan struct{}
}

func (d *chanDeadline) stop() {
	if d.timer != nil {
		if !d.timer.Stop() {
			<-d.expired // 等待已触发的回调完成
		}
		d.timer = nil
	}
}

func (d *chanDeadline) set(t time.Time) {
	d.stop()
	select {
	case <-d.expired:
		d.expired = make(chan struct{})
	default:
	}
	if t.IsZero() {
		return
	}
	if delay := time.Until(t); delay > 0 {
		expired := d.expired
		d.timer = time.AfterFunc(delay, func() { close(expired) })
	} else {
		close(d.expired)
	}
}

// 先检查已关闭和已超时状态 避免队列就绪时仍然读写
func (c *ChanConn) deadlineSignal(d *chanDeadline, stop <-chan struct{}) (<-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed() {
		return nil, net.ErrClosed
	}
	select {
	case <-stop:
		return nil, net.ErrClosed
	case <-d.expired:
		return nil, os.ErrDeadlineExceeded
	default:
		return d.expired, nil
	}
}

func (c *ChanConn) setDeadline(t time.Time, deadlines ...*chanDeadline) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed() {
		return net.ErrClosed
	}
	for _, d := range deadlines {
		d.set(t)
	}
	return nil
}

// SetDeadline 设置当前及后续读写的截止时间 零值取消限制
func (c *ChanConn) SetDeadline(t time.Time) error {
	return c.setDeadline(t, &c.rd, &c.wd)
}

// SetReadDeadline 设置 ReadFrom 和 ReadPacket 的截止时间 零值取消限制
func (c *ChanConn) SetReadDeadline(t time.Time) error {
	return c.setDeadline(t, &c.rd)
}

// SetWriteDeadline 设置 WriteTo 的截止时间 零值取消限制
func (c *ChanConn) SetWriteDeadline(t time.Time) error {
	return c.setDeadline(t, &c.wd)
}

// ListenChanConn 在 Halo 内存管道上监听 KCP 会话 关闭监听器时一并关闭管道
func ListenChanConn(conn *ChanConn) (*Listener, error) {
	if conn == nil || conn.closed() {
		return nil, net.ErrClosed
	}
	return serveConn(conn, true)
}

// DialChanConn 通过 Halo Enet 握手在内存管道上建立 KCP 会话
// 成功后会话接管 conn 失败时由调用方关闭
func DialChanConn(conn *ChanConn, addr ChanConnAddr) (*UDPSession, error) {
	if conn == nil || conn.closed() {
		return nil, net.ErrClosed
	}
	// 与 DialKCP 一致 发送和等待 EST 共用 10 秒总期限
	deadline := time.Now().Add(10 * time.Second)
	retry := 100 * time.Millisecond
	timer := time.NewTimer(retry)
	defer timer.Stop()
	tx := conn.txChan
	var rx <-chan ChanConnMsg
	syn := ChanConnMsg{Addr: addr}
	var udpPayload []byte
	for {
		if tx != nil {
			// 入队后报文归接收方所有 每次重发都要重新构建
			syn.Pkt = BuildEnet(ConnEnetSyn, EnetClientConnectKey, 0, 0)
		}
		select {
		case tx <- syn:
			// 每轮只发送一次 首次发送后即使重发受阻也能接收迟到的 EST
			tx = nil
			rx = conn.rxChan
			continue
		case <-timer.C:
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return nil, errTimeout
			}
			retry = min(2*retry, time.Second)
			timer.Reset(min(retry, remaining))
			tx = conn.txChan
			continue
		case <-conn.done:
			return nil, net.ErrClosed
		case msg := <-rx:
			udpPayload = msg.Pkt
		}
		break
	}
	connType, enetType, sessionId, conv, _, err := ParseEnet(udpPayload)
	if err != nil || connType != ConnEnetEst || enetType != EnetClientConnectKey {
		return nil, errors.New("recv packet format error")
	}

	// 组合字段布局必须与服务端和 UDP 拨号路径一致
	rawConvData := make([]byte, 8)
	binary.LittleEndian.PutUint32(rawConvData[0:4], sessionId)
	binary.LittleEndian.PutUint32(rawConvData[4:8], conv)
	rawConv := binary.LittleEndian.Uint64(rawConvData)

	return newUDPSession(rawConv, nil, conn, true, addr), nil
}
