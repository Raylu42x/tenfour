package mesh

import (
	"context"
	"net"
	"time"

	"tenfour/internal/wire"
)

// LAN discovery by UDP broadcast; same packets as node/src/discovery.js.

const DiscoveryPort = 47470

type LANAddr struct{ Address, Broadcast string }

func LANAddresses() []LANAddr {
	var out []LANAddr
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil || len(ipn.Mask) < 4 {
				continue
			}
			mask := ipn.Mask[len(ipn.Mask)-4:]
			bc := make(net.IP, 4)
			for i := range 4 {
				bc[i] = ip4[i] | ^mask[i]
			}
			out = append(out, LANAddr{ip4.String(), bc.String()})
		}
	}
	return out
}

type discovered struct {
	Host string
	Port int
	Dev  string
}

func runDiscovery(ctx context.Context, tag, deviceID string, tcpPort int, onPeer func(discovered), logf func(string, ...any)) {
	for ctx.Err() == nil {
		lc := net.ListenConfig{Control: reuseControl}
		pc, err := lc.ListenPacket(ctx, "udp4", ":47470")
		if err != nil {
			logf("discovery unavailable: %v (retrying in 30s)", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
				continue
			}
		}
		go func() {
			msg := wire.Marshal(map[string]any{"t": "tenfour", "net": tag, "dev": deviceID, "port": tcpPort})
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				targets := map[string]bool{"255.255.255.255": true}
				for _, a := range LANAddresses() {
					targets[a.Broadcast] = true
				}
				for tgt := range targets {
					pc.WriteTo(msg, &net.UDPAddr{IP: net.ParseIP(tgt), Port: DiscoveryPort})
				}
				select {
				case <-ctx.Done():
					pc.Close()
					return
				case <-t.C:
				}
			}
		}()
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				break
			}
			var m map[string]any
			if wire.Decode(buf[:n], &m) != nil || m["t"] != "tenfour" || m["net"] != tag || m["dev"] == deviceID {
				continue
			}
			port := int(asInt(m["port"]))
			dev, _ := m["dev"].(string)
			if ua, ok := from.(*net.UDPAddr); ok && port > 0 && dev != "" {
				onPeer(discovered{ua.IP.String(), port, dev})
			}
		}
		pc.Close()
	}
}
