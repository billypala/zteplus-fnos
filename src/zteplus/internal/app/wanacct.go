package app

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"

	"zteplus/internal/config"
	"zteplus/internal/model"
	"zteplus/internal/stewards"
)

const wanAccountInterval = 5 * time.Second

// WANBreakdownStatus returns the current state of the optional WAN/LAN split.
func (a *App) WANBreakdownStatus() stewards.WANBreakdownStatus {
	if a.wanAcct == nil {
		return stewards.WANBreakdownStatus{}
	}
	return a.wanBreakdownStatus()
}

// SetWANBreakdown toggles per-connection WAN accounting and persists the
// choice in config.traffic.wan_breakdown. Turning it off restores the
// nf_conntrack_acct sysctl to its pre-enable value; already accumulated ledger
// bytes are kept.
func (a *App) SetWANBreakdown(enabled bool) (stewards.WANBreakdownStatus, error) {
	if a.wanAcct == nil {
		return stewards.WANBreakdownStatus{}, stewards.ErrWANAccountingUnsupported
	}
	a.wanAcctMu.Lock()
	defer a.wanAcctMu.Unlock()
	if a.wanAcctClosed {
		return a.wanBreakdownStatus(), errors.New("服务正在停止，已拒绝变更外网流量拆分开关")
	}
	prevEnabled := a.wanAcct.Enabled()
	if enabled {
		if err := a.wanAcct.Enable(); err != nil {
			return a.wanBreakdownStatus(), err
		}
		if a.store != nil {
			if uerr := a.store.Update(func(c *config.Config) error {
				c.Traffic.WANBreakdown = true
				return nil
			}); uerr != nil {
				if !prevEnabled {
					_ = a.wanAcct.Disable()
				}
				return a.wanBreakdownStatus(), uerr
			}
		}
		return a.wanBreakdownStatus(), nil
	}
	// Disable path: persist config=false BEFORE calling Disable() so a config
	// write failure never resets active flow baselines or triggers double-counting.
	if a.store != nil {
		if uerr := a.store.Update(func(c *config.Config) error {
			c.Traffic.WANBreakdown = false
			return nil
		}); uerr != nil {
			return a.wanBreakdownStatus(), uerr
		}
	}
	if err := a.wanAcct.Disable(); err != nil {
		if a.store != nil && prevEnabled {
			_ = a.store.Update(func(c *config.Config) error {
				c.Traffic.WANBreakdown = true
				return nil
			})
		}
		return a.wanBreakdownStatus(), err
	}
	return a.wanBreakdownStatus(), nil
}

// wanAccountLoop samples the conntrack table every 5 s while the split is on.
// With the toggle off it does no I/O at all.
func (a *App) wanAccountLoop(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	a.wanAccountTick()
	t := time.NewTicker(wanAccountInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.wanAccountTick()
		}
	}
}

func (a *App) wanAccountTick() {
	if a.wanAcct == nil || a.devTraffic == nil || !a.wanAcct.Enabled() {
		return
	}
	deltas, err := a.wanAcct.Scan()
	if err != nil {
		if msg := err.Error(); msg != a.wanAcctLastErr {
			a.wanAcctLastErr = msg
			a.log.Printf("wan breakdown: conntrack scan failed: %v", err)
		}
		return
	}
	a.wanAcctLastErr = ""
	// Attribute active conntrack flows only to online non-internal devices so
	// an offline stale entry after DHCP lease reuse never steals traffic.
	macByIP := make(map[string]string, 32)
	for _, d := range a.devs.List() {
		if !d.Online || d.MAC == "" || d.Internal {
			continue
		}
		for _, raw := range deviceIPs(d) {
			if ip := canonicalDeviceIP(raw); ip != "" {
				if _, exists := macByIP[ip]; !exists {
					macByIP[ip] = d.MAC
				}
			}
		}
	}
	now := a.now()
	rolled := false
	var attrRx, attrTx, unattrRx, unattrTx uint64
	for _, delta := range deltas {
		mac, ok := macByIP[delta.IP]
		if !ok {
			// Router-local or unknown source: the bytes are real WAN traffic
			// measured by conntrack, just not attributable to a device. Keep
			// them as the unattributed bucket instead of dropping them.
			unattrRx += delta.RxBytes
			unattrTx += delta.TxBytes
			continue
		}
		if a.devTraffic.RecordWANDelta(mac, delta.RxBytes, delta.TxBytes, now) {
			rolled = true
		}
		attrRx += delta.RxBytes
		attrTx += delta.TxBytes
	}
	a.wanAcctStatMu.Lock()
	a.wanAcctAttrRx, a.wanAcctAttrTx = attrRx, attrTx
	a.wanAcctUnattrRx, a.wanAcctUnattrTx = unattrRx, unattrTx
	a.wanAcctStatMu.Unlock()
	// Persist only on calendar day rollover (matching links/laninfo ledgers)
	// to uphold zero routine flash wear; Close() and export flush the rest.
	if rolled {
		a.saveDeviceTraffic(false)
		a.publishDayRolledEvent("conntrack-acct")
	}
}

// wanBreakdownStatus enriches the steward toggle state with the latest scan
// window's aligned WAN delta and the attributed/unattributed byte split, so
// the console (and real-device validation) can quantify how much traffic the
// conntrack accounting captured versus the WAN interface totals.
func (a *App) wanBreakdownStatus() stewards.WANBreakdownStatus {
	if a.wanAcct == nil {
		return stewards.WANBreakdownStatus{}
	}
	st := a.wanAcct.Status()
	a.wanAcctStatMu.Lock()
	defer a.wanAcctStatMu.Unlock()
	st.AttributedRxBytes, st.AttributedTxBytes = a.wanAcctAttrRx, a.wanAcctAttrTx
	st.UnattributedRxBytes, st.UnattributedTxBytes = a.wanAcctUnattrRx, a.wanAcctUnattrTx
	return st
}

// isLANClientAddr reports whether addr belongs to a known LAN client (device
// registry or the LAN prefix). It backs the conntrack classifier so inbound
// DNAT flows can be attributed to their device, including IPv6 clients with
// global addresses. The device snapshot is cached briefly: the classifier
// runs once per conntrack row on every 5 s scan.
func (a *App) isLANClientAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	a.lanSetMu.Lock()
	now := a.now()
	if a.lanSetAt.IsZero() || now.Sub(a.lanSetAt) > 2*time.Second {
		ips := make(map[string]struct{}, 64)
		for _, d := range a.devs.List() {
			if d.Internal || d.MAC == "" {
				continue
			}
			for _, raw := range deviceIPs(d) {
				if ip := canonicalDeviceIP(raw); ip != "" {
					ips[ip] = struct{}{}
				}
			}
		}
		var prefix netip.Prefix
		hasPrefix := false
		if cidr := strings.TrimSpace(a.store.Get().Dataplane.LanCIDR); cidr != "" {
			if p, err := netip.ParsePrefix(cidr); err == nil {
				prefix, hasPrefix = p, true
			}
		}
		a.lanSetIPs, a.lanSetPrefix, a.lanSetHasPrefix, a.lanSetAt = ips, prefix, hasPrefix, now
	}
	ips := a.lanSetIPs
	prefix, hasPrefix := a.lanSetPrefix, a.lanSetHasPrefix
	a.lanSetMu.Unlock()
	if _, ok := ips[addr.Unmap().String()]; ok {
		return true
	}
	return hasPrefix && prefix.Contains(addr.Unmap())
}

func deviceIPs(d model.Device) []string {
	out := make([]string, 0, 2+len(d.IPv6Addrs))
	if d.IP != "" {
		out = append(out, d.IP)
	}
	if d.IPv6 != "" {
		out = append(out, d.IPv6)
	}
	out = append(out, d.IPv6Addrs...)
	return out
}

func canonicalDeviceIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap().String()
	}
	return s
}
