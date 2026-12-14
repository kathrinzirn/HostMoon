package collector

import (
	"golang.org/x/net/icmp"

	"hostmoon/pkg/model"
)

func probeICMPCapabilities(caps *model.HostCapabilities) {
	// 诚实探测无特权 ICMPv4 / ICMPv6 datagram socket 能力（避免把 EACCES 画成 100% 丢包）
	if c4, err := icmp.ListenPacket("udp4", "0.0.0.0"); err == nil {
		caps.ICMPv4OK = true
		_ = c4.Close()
	} else if c4r, err := icmp.ListenPacket("ip4:icmp", "0.0.0.0"); err == nil {
		caps.ICMPv4OK = true
		_ = c4r.Close()
	}
	if c6, err := icmp.ListenPacket("udp6", "::"); err == nil {
		caps.ICMPv6OK = true
		_ = c6.Close()
	} else if c6r, err := icmp.ListenPacket("ip6:ipv6-icmp", "::"); err == nil {
		caps.ICMPv6OK = true
		_ = c6r.Close()
	}
}
