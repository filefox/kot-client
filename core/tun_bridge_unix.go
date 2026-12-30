//go:build linux || android

package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xjasonlyu/tun2socks/v2/core"
	"github.com/xjasonlyu/tun2socks/v2/core/device/fdbased"
	"github.com/xjasonlyu/tun2socks/v2/proxy"
	_ "github.com/xjasonlyu/tun2socks/v2/proxy/socks5"
	"github.com/xjasonlyu/tun2socks/v2/tunnel"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

var tunProcessOnce sync.Once

// TunBridge receives an Android VpnService TUN fd via Unix domain socket (SCM_RIGHTS)
// and bridges all IP packets cleanly into kot v3.0.0's built-in mixed SOCKS5/UDP inbound.
// Zero duplicate routing logic: sniffing, FakeIP, split DNS, rules, balancing, and
// 3-tier transport fallback are all handled natively by kot v3.0.0!
type TunBridge struct {
	sockPath string
	mtu      int
	socksURL string
	logs     *LogBuffer

	mu       sync.Mutex
	listener net.Listener
	active   *activeTunStack
	closed   bool
}

type activeTunStack struct {
	fd    int
	dev   interface{ Close() }
	stack *stack.Stack
}

func NewTunBridge(sockPath string, mtu int, mixedListen string, logs *LogBuffer) *TunBridge {
	if mtu < 1280 || mtu > 9000 {
		mtu = 1500
	}
	socksAddr := strings.TrimSpace(mixedListen)
	if socksAddr == "" {
		socksAddr = DefaultMixedListen
	}
	if strings.HasPrefix(socksAddr, "0.0.0.0:") {
		socksAddr = "127.0.0.1:" + strings.TrimPrefix(socksAddr, "0.0.0.0:")
	} else if strings.HasPrefix(socksAddr, "[::]:") {
		socksAddr = "127.0.0.1:" + strings.TrimPrefix(socksAddr, "[::]:")
	}
	return &TunBridge{
		sockPath: strings.TrimSpace(sockPath),
		mtu:      mtu,
		socksURL: "socks5://" + socksAddr,
		logs:     logs,
	}
}

func (b *TunBridge) UpdateMixedListen(mixedListen string) {
	b.mu.Lock()
	addr := strings.TrimSpace(mixedListen)
	if addr == "" {
		addr = DefaultMixedListen
	}
	if strings.HasPrefix(addr, "0.0.0.0:") {
		addr = "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	} else if strings.HasPrefix(addr, "[::]:") {
		addr = "127.0.0.1:" + strings.TrimPrefix(addr, "[::]:")
	}
	newURL := "socks5://" + addr
	if newURL == b.socksURL {
		b.mu.Unlock()
		return
	}
	b.socksURL = newURL
	active := b.active != nil
	b.mu.Unlock()
	if active {
		if u, err := url.Parse(newURL); err == nil {
			if p, perr := proxy.Parse(u); perr == nil {
				tunnel.T().SetProxy(p)
				b.logs.Add("tun", "TUN bridge upstream updated to "+newURL)
			}
		}
	}
}

func (b *TunBridge) Active() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active != nil
}

func (b *TunBridge) StartListener(ctx context.Context) error {
	if b.sockPath == "" {
		return nil
	}
	_ = os.Remove(b.sockPath)
	ln, err := net.Listen("unix", b.sockPath)
	if err != nil {
		return err
	}
	_ = syscall.Chmod(b.sockPath, 0o600)
	b.mu.Lock()
	b.listener = ln
	b.mu.Unlock()
	b.logs.Add("tun", fmt.Sprintf("TUN bridge listening on %s -> %s (mtu=%d)", b.sockPath, b.socksURL, b.mtu))

	go func() {
		<-ctx.Done()
		b.Close()
	}()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				b.mu.Lock()
				closed := b.closed
				b.mu.Unlock()
				if closed || ctx.Err() != nil {
					return
				}
				continue
			}
			go b.handleClient(conn)
		}
	}()
	return nil
}

func (b *TunBridge) handleClient(conn net.Conn) {
	defer conn.Close()
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return
	}
	rawConn, err := uc.SyscallConn()
	if err != nil {
		return
	}
	var recvErr error
	receivedFD := -1
	err = rawConn.Read(func(sfd uintptr) bool {
		buf := make([]byte, 16)
		oob := make([]byte, unix.CmsgSpace(4))
		_, oobn, _, _, rerr := unix.Recvmsg(int(sfd), buf, oob, 0)
		if rerr == unix.EAGAIN || rerr == unix.EWOULDBLOCK {
			return false
		}
		if rerr != nil {
			recvErr = rerr
			return true
		}
		scms, perr := unix.ParseSocketControlMessage(oob[:oobn])
		if perr != nil {
			recvErr = perr
			return true
		}
		for _, scm := range scms {
			fds, ferr := unix.ParseUnixRights(&scm)
			if ferr == nil && len(fds) > 0 {
				receivedFD = fds[0]
				break
			}
		}
		return true
	})
	if err != nil || recvErr != nil || receivedFD < 0 {
		b.logs.Add("tun", fmt.Sprintf("TUN fd receive failed: err=%v recvErr=%v fd=%d", err, recvErr, receivedFD))
		_, _ = conn.Write([]byte{0})
		return
	}
	if err := b.AttachFD(receivedFD); err != nil {
		b.logs.Add("tun", "TUN stack attach failed: "+err.Error())
		_ = unix.Close(receivedFD)
		_, _ = conn.Write([]byte{0})
		return
	}
	_, _ = conn.Write([]byte{1})
}

func (b *TunBridge) AttachFD(fd int) error {
	b.Detach()
	b.mu.Lock()
	socksURL := b.socksURL
	mtu := b.mtu
	b.mu.Unlock()

	u, err := url.Parse(socksURL)
	if err != nil {
		return fmt.Errorf("parse socks url %q: %w", socksURL, err)
	}
	p, err := proxy.Parse(u)
	if err != nil {
		return fmt.Errorf("parse socks upstream %q: %w", socksURL, err)
	}
	tunnel.T().SetProxy(p)
	tunnel.T().SetUDPTimeout(60 * time.Second)
	tunProcessOnce.Do(func() { tunnel.T().ProcessAsync() })

	dev, err := fdbased.Open(strconv.Itoa(fd), uint32(mtu), 0)
	if err != nil {
		return fmt.Errorf("fdbased.Open(%d): %w", fd, err)
	}
	s, err := core.CreateStack(&core.Config{
		LinkEndpoint:     dev,
		TransportHandler: tunnel.T(),
	})
	if err != nil {
		dev.Close()
		return fmt.Errorf("core.CreateStack: %w", err)
	}
	b.mu.Lock()
	b.active = &activeTunStack{fd: fd, dev: dev, stack: s}
	b.mu.Unlock()
	b.logs.Add("tun", fmt.Sprintf("TUN gVisor bridge attached (fd=%d -> %s, mtu=%d)", fd, socksURL, mtu))
	return nil
}

func (b *TunBridge) Detach() {
	b.mu.Lock()
	act := b.active
	b.active = nil
	b.mu.Unlock()
	if act == nil {
		return
	}
	// Close the TUN link device first so blocked gVisor reads unblock immediately.
	act.dev.Close()
	act.stack.Close()
	act.stack.Wait()
	b.logs.Add("tun", "TUN gVisor bridge detached")
}

func (b *TunBridge) Close() {
	b.mu.Lock()
	b.closed = true
	ln := b.listener
	b.listener = nil
	b.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	b.Detach()
	if b.sockPath != "" {
		_ = os.Remove(b.sockPath)
	}
}
