package stewards

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zteplus/internal/model"
)

func TestDeviceTrafficAccumulatesAcrossWiFiReconnects(t *testing.T) {
	const mac = "02:aa:bb:cc:dd:01"
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	now := t0
	ledger := NewDeviceTrafficLedger(func() time.Time { return now }, 30)

	var m LinkMeter
	m.OnDelta = func(mac string, rx, tx uint64, source string, at time.Time) {
		ledger.RecordDelta(mac, rx, tx, source, at)
	}

	devs := []model.Device{{MAC: mac, Online: true, Interface: "wlan0"}}
	ports := map[string]int{"wlan0": 1}
	wifi := map[string]map[string]*station{
		"wlan0": {
			mac: {netCounters: netCounters{Rx: 1000, Tx: 2000}, rxOK: true, txOK: true},
		},
	}

	// Baseline sample (no delta).
	m.update(devs, ports, wifi, nil, now)
	// First session: client uploads +500 MiB (AP Rx), downloads +100 MiB (AP Tx).
	const mib = 1024 * 1024
	now = now.Add(5 * time.Second)
	wifi["wlan0"][mac].Rx += 500 * mib
	wifi["wlan0"][mac].Tx += 100 * mib
	m.update(devs, ports, wifi, nil, now)

	// Simulate Wi-Fi disconnect/reconnect: driver resets counters to 0.
	now = now.Add(5 * time.Second)
	wifi["wlan0"][mac].Rx = 100
	wifi["wlan0"][mac].Tx = 200
	m.update(devs, ports, wifi, nil, now)

	// Second session after reconnect: client uploads another +200 MiB, downloads +50 MiB.
	now = now.Add(5 * time.Second)
	wifi["wlan0"][mac].Rx += 200 * mib
	wifi["wlan0"][mac].Tx += 50 * mib
	m.update(devs, ports, wifi, nil, now)

	rep := ledger.Report(1, devs, 0.80, 512, false)
	if len(rep.Devices) != 1 {
		t.Fatalf("devices = %d, want 1", len(rep.Devices))
	}
	got := rep.Devices[0]
	if got.RxBytes != 150*mib || got.TxBytes != 700*mib {
		t.Fatalf("got rx=%d tx=%d, want rx=%d tx=%d", got.RxBytes, got.TxBytes, 150*mib, 700*mib)
	}
	if !got.PCDNSuspect {
		t.Fatalf("expected PCDNSuspect=true for 700 MiB up / 150 MiB down, got %+v", got)
	}
	if got.Source != "wifi" {
		t.Fatalf("source = %q, want wifi", got.Source)
	}
}

func TestDeviceTrafficLaninfoFallbackWithoutDoubleCount(t *testing.T) {
	const macDirect = "02:aa:bb:cc:dd:01"
	const macMeshClient = "02:aa:bb:cc:dd:02"
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.Local)
	now := t0
	ledger := NewDeviceTrafficLedger(func() time.Time { return now }, 30)

	// Both devices have initial LaninfoDev baselines.
	ledger.RecordCounter(macDirect, 1000, 2000, "laninfo", now)
	ledger.RecordCounter(macMeshClient, 1000, 2000, "laninfo", now)

	// Direct LinkMeter covers macDirect (including an idle 0-delta tick at +40s).
	ledger.RecordDelta(macDirect, 5000, 8000, "wifi", now.Add(10*time.Second))
	ledger.RecordDelta(macDirect, 0, 0, "wifi", now.Add(40*time.Second))

	// At +60s, LaninfoDev reports jumps for both clients.
	now = now.Add(60 * time.Second)
	ledger.RecordCounter(macDirect, 6000, 10000, "laninfo", now)
	ledger.RecordCounter(macMeshClient, 4000, 9000, "laninfo", now)

	rep := ledger.Report(1, nil, 0.80, 512, false)
	byMAC := map[string]DeviceTrafficItem{}
	for _, it := range rep.Devices {
		byMAC[it.MAC] = it
	}
	// macDirect must only contain the direct LinkMeter delta (no double counting).
	if d := byMAC[macDirect]; d.RxBytes != 5000 || d.TxBytes != 8000 || d.Source != "wifi" {
		t.Fatalf("macDirect double-counted or wrong: %+v", d)
	}
	// macMeshClient fell back to LaninfoDev delta: rx=3000, tx=7000.
	if d := byMAC[macMeshClient]; d.RxBytes != 3000 || d.TxBytes != 7000 || d.Source != "laninfo" {
		t.Fatalf("macMeshClient fallback mismatch: %+v", d)
	}
}

func TestDeviceTrafficRetentionSnapshotAndOverdueReminder(t *testing.T) {
	const mac = "02:aa:bb:cc:dd:09"
	base := time.Date(2026, 12, 28, 9, 0, 0, 0, time.Local)
	now := base
	ledger := NewDeviceTrafficLedger(func() time.Time { return now }, 30)

	// Record data across 35 days; oldest 5 days must be pruned.
	for off := 34; off >= 0; off-- {
		ledger.RecordDelta(mac, 1000, 2000, "wifi", base.AddDate(0, 0, -off))
	}
	rep30 := ledger.Report(30, []model.Device{{MAC: mac, Alias: "=SUM(A1)", Online: true}}, 0.80, 1, true)
	if rep30.TrackedDays != 30 {
		t.Fatalf("TrackedDays = %d, want 30", rep30.TrackedDays)
	}
	if len(rep30.Devices) != 1 || rep30.Devices[0].RxBytes != 30*1000 || rep30.Devices[0].TxBytes != 30*2000 {
		t.Fatalf("unexpected 30d totals: %+v", rep30.Devices)
	}
	if len(rep30.Daily) != 30 {
		t.Fatalf("daily rows = %d, want 30", len(rep30.Daily))
	}
	if !rep30.ExportOverdue || rep30.DaysSinceExport < 7 {
		t.Fatalf("expected export_overdue=true before first export, got %+v", rep30)
	}

	// CSV export must start with UTF-8 BOM and neutralize Excel formula prefixes.
	csvBytes := FormatDeviceTrafficCSV(rep30)
	if !bytes.HasPrefix(csvBytes, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("CSV missing UTF-8 BOM")
	}
	rows, err := csv.NewReader(bytes.NewReader(csvBytes[3:])).ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("CSV parse err=%v rows=%d", err, len(rows))
	}
	if rows[1][2] != "'=SUM(A1)" {
		t.Fatalf("CSV formula cell not neutralized: %q", rows[1][2])
	}

	// Flash floor guard refuses save when free space is below floor + headroom.
	path := filepath.Join(t.TempDir(), "device-traffic.json.gz")
	if err := ledger.Save(path, 2_621_440, func(string) (int64, error) { return 2_621_440, nil }, true); err == nil {
		t.Fatal("expected Save to skip when free space lacks headroom above flash floor")
	}

	// Mark exported and save with ample free space, then reload into fresh ledger.
	ledger.MarkExported(now)
	if err := ledger.Save(path, 2_621_440, func(string) (int64, error) { return 20 << 20, nil }, false); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	reloaded := NewDeviceTrafficLedger(func() time.Time { return now }, 30)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	repAfter := reloaded.Report(7, nil, 0.80, 512, false)
	if repAfter.ExportOverdue {
		t.Fatalf("expected export_overdue=false right after export, got %+v", repAfter)
	}
	if len(repAfter.Devices) != 1 || repAfter.Devices[0].RxBytes != 7*1000 || repAfter.Devices[0].TxBytes != 7*2000 {
		t.Fatalf("unexpected 7d totals after reload: %+v", repAfter.Devices)
	}

	// Advance 8 days without exporting -> overdue again.
	now = now.AddDate(0, 0, 8)
	repLater := reloaded.Report(7, nil, 0.80, 512, false)
	if !repLater.ExportOverdue || repLater.DaysSinceExport != 8 {
		t.Fatalf("expected export_overdue=true after 8 days, got overdue=%v days=%d", repLater.ExportOverdue, repLater.DaysSinceExport)
	}
}

func TestParseStockAliasAndBytesFromLaninfoAndAccessDev(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.Local)
	lanXML := `<Tbl name="LaninfoDev" RowCount="4">
		<Row No="0">
			<DM name="MACAddress" val="02:11:22:33:44:01"/>
			<DM name="IPAddress" val="192.168.5.11"/>
			<DM name="Active" val="1"/>
			<DM name="HostName" val="MiTV-65"/>
			<DM name="AliasName" val="客厅电视"/>
			<DM name="DevName" val="ignored-when-alias-set"/>
			<DM name="BytesReceived" val="1234567"/>
			<DM name="BytesSend" val="7654321"/>
		</Row>
		<Row No="1">
			<DM name="MACAddress" val="02:11:22:33:44:02"/>
			<DM name="IPAddress" val="192.168.5.12"/>
			<DM name="Active" val="1"/>
			<DM name="HostName" val="iPhone-15"/>
			<DM name="AliasName" val=""/>
			<DM name="DevName" val="iPhone-15"/>
		</Row>
		<Row No="2">
			<DM name="MACAddress" val="02:11:22:33:44:03"/>
			<DM name="IPAddress" val="192.168.5.13"/>
			<DM name="Active" val="1"/>
			<DM name="HostName" val="esp32"/>
			<DM name="AliasName" val=""/>
			<DM name="DevName" val="书房温湿度计"/>
		</Row>
		<Row No="3">
			<DM name="MACAddress" val="02:11:22:33:44:04"/>
			<DM name="IPAddress" val="192.168.5.14"/>
			<DM name="Active" val="1"/>
			<DM name="AliasName" val="02:11:22:33:44:04"/>
			<DM name="DevName" val="Unknown"/>
			<DM name="BytesReceived" val="8612392799"/>
			<DM name="ByetsSend" val="84340656622"/>
		</Row>
		<Row No="4">
			<DM name="MACAddress" val="02:11:22:33:44:05"/>
			<DM name="IPAddress" val="192.168.5.15"/>
			<DM name="Active" val="1"/>
			<DM name="HostName" val="nas-wired"/>
			<DM name="BytesReceived" val="2048"/>
			<DM name="BytesSend" val="0"/>
			<DM name="ByetsSend" val="9876543"/>
		</Row>
	</Tbl>`

	links := ParseLaninfoDeviceLinks(lanXML, nil, now)
	if m := links["02:11:22:33:44:01"]; m.StockAlias != "客厅电视" || m.RxBytes != 1234567 || m.TxBytes != 7654321 {
		t.Fatalf("row0 mismatch: %+v", m)
	}
	if m := links["02:11:22:33:44:02"]; m.StockAlias != "" {
		t.Fatalf("row1 should ignore DevName equal to HostName, got %q", m.StockAlias)
	}
	if m := links["02:11:22:33:44:03"]; m.StockAlias != "书房温湿度计" {
		t.Fatalf("row2 should use distinct DevName, got %q", m.StockAlias)
	}
	if m := links["02:11:22:33:44:04"]; m.StockAlias != "" || m.RxBytes != 8612392799 || m.TxBytes != 84340656622 {
		t.Fatalf("row3 should reject MAC/placeholder alias and parse stock ByetsSend typo, got %+v", m)
	}
	if m := links["02:11:22:33:44:05"]; m.RxBytes != 2048 || m.TxBytes != 9876543 {
		t.Fatalf("row4 should prefer non-zero ByetsSend over zero BytesSend, got %+v", m)
	}

	// Verify AccessDev AliasName parsing and TruncateDeviceAlias rune boundary safety.
	accessXML := `<Tbl name="AccessDev"><Row No="0"><DM name="MACAddress" val="02:11:22:33:44:05"/><DM name="IPAddress" val="192.168.5.15"/><DM name="HostName" val="host5"/><DM name="AliasName" val="卧室音箱"/><DM name="Active" val="1"/></Row></Tbl>`
	recs := ParseAccessDev([]byte(accessXML))
	if len(recs) != 1 || recs[0].dev.StockAlias != "卧室音箱" {
		t.Fatalf("AccessDev StockAlias mismatch: %+v", recs)
	}
	longCN := strings.Repeat("客厅设备", 10) // 120 UTF-8 bytes
	trunc := TruncateDeviceAlias(longCN)
	if len(trunc) > 64 || !strings.HasPrefix(longCN, trunc) || len(trunc) < 60 {
		t.Fatalf("TruncateDeviceAlias bad result len=%d val=%q", len(trunc), trunc)
	}
}

func TestDeviceTrafficLedgerFlashFloorAndGenerationCounter(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ledger := NewDeviceTrafficLedger(func() time.Time { return now }, 30)
	for d := 0; d < 30; d++ {
		ts := now.AddDate(0, 0, -d)
		for i := 0; i < 60; i++ {
			mac := fmt.Sprintf("02:aa:bb:%02x:%02x:%02x", d, i/16, i%16)
			ledger.RecordDelta(mac, uint64(10000+d*100+i), uint64(5000+i), "wifi", ts)
		}
	}

	snapPath := filepath.Join(t.TempDir(), "device-traffic.json.gz")
	const floor int64 = 2_621_440

	// 1. Free-space probe failure must fail closed and retain dirty state.
	if err := ledger.Save(snapPath, floor, func(string) (int64, error) {
		return 0, errors.New("statfs failed")
	}, false); err == nil {
		t.Fatal("expected Save to fail closed when freeSpace returns an error")
	}
	if !ledger.Dirty() {
		t.Fatal("ledger must remain dirty after failed Save")
	}

	// 2. Just barely above floor+64KiB but below floor+64KiB+compressedPayload must be rejected.
	if err := ledger.Save(snapPath, floor, func(string) (int64, error) {
		return floor + deviceTrafficSaveHeadroomBytes + 100, nil
	}, false); err == nil {
		t.Fatal("expected Save to account for actual compressed payload bytes above floor+headroom")
	}
	if !ledger.Dirty() {
		t.Fatal("ledger must remain dirty after floor rejection")
	}

	// 3. A delta recorded concurrently during Save must keep dirty=true after Save completes.
	if err := ledger.Save(snapPath, floor, func(string) (int64, error) {
		ledger.RecordDelta("02:ff:ee:dd:cc:01", 1234, 5678, "wifi", now)
		return floor + 10*1024*1024, nil
	}, false); err != nil {
		t.Fatalf("Save with ample headroom failed: %v", err)
	}
	if !ledger.Dirty() {
		t.Fatal("expected ledger to remain dirty when a new delta arrived during Save")
	}

	// 4. Subsequent Save with no concurrent mutation clears dirty cleanly.
	if err := ledger.Save(snapPath, floor, func(string) (int64, error) {
		return floor + 10*1024*1024, nil
	}, false); err != nil {
		t.Fatalf("second Save failed: %v", err)
	}
	if ledger.Dirty() {
		t.Fatal("expected ledger dirty=false after clean Save")
	}
}

func TestDeviceTrafficClockSuspectResilience(t *testing.T) {
	const mac = "02:aa:bb:cc:dd:77"
	validNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	now := validNow
	suspect := false

	// Save a valid 2026 snapshot first.
	path := filepath.Join(t.TempDir(), "device-traffic.json.gz")
	seed := NewDeviceTrafficLedger(func() time.Time { return now }, 30)
	seed.RecordDelta(mac, 1000, 2000, "wifi", validNow)
	if err := seed.Save(path, 0, nil, true); err != nil {
		t.Fatalf("seed Save failed: %v", err)
	}
	seedInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate cold boot in 1970 with clockSuspect=true.
	now = time.Date(1970, 1, 1, 0, 0, 10, 0, time.UTC)
	suspect = true
	ledger := NewDeviceTrafficLedger(func() time.Time { return now }, 30)
	ledger.SetClockSuspect(func() bool { return suspect })
	if err := ledger.Load(path); err != nil {
		t.Fatalf("Load while suspect failed: %v", err)
	}

	if rolled := ledger.RecordDelta(mac, 5000, 9000, "wifi", now); rolled {
		t.Fatal("RecordDelta must not report dayRolled while clock is suspect")
	}
	if rolled := ledger.RecordCounter(mac, 1000, 2000, "laninfo", now); rolled {
		t.Fatal("RecordCounter baseline must not roll while clock is suspect")
	}
	if rolled := ledger.RecordCounter(mac, 9000, 15000, "laninfo", now.Add(10*time.Second)); rolled {
		t.Fatal("RecordCounter must not roll while clock is suspect")
	}
	if err := ledger.Save(path, 0, nil, true); err != nil {
		t.Fatalf("Save while suspect returned error: %v", err)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !afterInfo.ModTime().Equal(seedInfo.ModTime()) || afterInfo.Size() != seedInfo.Size() {
		t.Fatal("Save while suspect must not overwrite existing snapshot")
	}

	// Transition to synced clock in 2026: no 1970 bucket, no false dayRolled.
	suspect = false
	now = validNow.Add(5 * time.Minute)
	if rolled := ledger.RecordDelta(mac, 500, 700, "wifi", now); rolled {
		t.Fatal("first synced RecordDelta after suspect boot must not falsely trigger dayRolled")
	}
	rep := ledger.Report(30, nil, 0.80, 512, true)
	if rep.TrackedDays != 1 || len(rep.Daily) != 1 || rep.Daily[0].Date != "2026-12-28" {
		t.Fatalf("unexpected tracked days after sync: %+v", rep)
	}
	if rep.Devices[0].RxBytes != 1500 || rep.Devices[0].TxBytes != 2700 {
		t.Fatalf("unexpected totals after sync (1970 bytes leaked?): %+v", rep.Devices[0])
	}
}

func TestDeviceTrafficPCDNLocalTransferCrossCheck(t *testing.T) {
	const (
		mib       = uint64(1024 * 1024)
		macNAS    = "02:aa:bb:cc:dd:31"
		macWiFi   = "02:aa:bb:cc:dd:32"
		macMixed  = "02:aa:bb:cc:dd:33"
		macPCDN   = "02:aa:bb:cc:dd:34"
		macLanInf = "02:aa:bb:cc:dd:35"
	)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ledger := NewDeviceTrafficLedger(func() time.Time { return now }, 30)

	// Wired NAS uploading 2 GiB locally (100 MiB down) -> ratio 20.48.
	ledger.RecordDelta(macNAS, 100*mib, 2048*mib, "port", now)
	// Wi-Fi client uploading 900 MiB locally (100 MiB down).
	ledger.RecordDelta(macWiFi, 100*mib, 900*mib, "wifi", now)
	// Mixed-source client uploading 900 MiB locally.
	ledger.RecordDelta(macMixed, 50*mib, 450*mib, "wifi", now)
	ledger.RecordDelta(macMixed, 50*mib, 450*mib, "port", now)
	// Laninfo-only device uploading 900 MiB.
	ledger.RecordCounter(macLanInf, 100, 100, "laninfo", now.Add(-10*time.Second))
	ledger.RecordCounter(macLanInf, 100+100*mib, 100+900*mib, "laninfo", now)

	// Backward-compatible Report() leaves WAN totals empty and flags suspect.
	compat := ledger.Report(1, nil, 0.80, 512, false)
	if compat.WANTotalRxBytes != 0 || compat.WANTotalTxBytes != 0 {
		t.Fatalf("compat Report must keep WAN totals zero, got %+v", compat)
	}
	byMAC := func(rep DeviceTrafficReport) map[string]DeviceTrafficItem {
		m := make(map[string]DeviceTrafficItem, len(rep.Devices))
		for _, it := range rep.Devices {
			m[it.MAC] = it
		}
		return m
	}
	cm := byMAC(compat)
	if !cm[macNAS].PCDNSuspect || cm[macNAS].PossibleLocalTransfer || cm[macNAS].TrafficScope != "lan_and_wan" {
		t.Fatalf("compat NAS item mismatch: %+v", cm[macNAS])
	}

	// Case 1: Whole-router WAN upload is only 50 MiB (< 512 MiB threshold).
	// All link-layer clients exceed 1.2 * wanTx -> PossibleLocalTransfer=true and PCDNSuspect=false!
	repLocal := ledger.ReportWithWAN(1, nil, 0.80, 512, false, 200*mib, 50*mib)
	if repLocal.WANTotalRxBytes != 200*mib || repLocal.WANTotalTxBytes != 50*mib {
		t.Fatalf("WAN totals not echoed: %+v", repLocal)
	}
	lm := byMAC(repLocal)
	for _, mac := range []string{macNAS, macWiFi, macMixed} {
		it := lm[mac]
		if !it.PossibleLocalTransfer || it.PCDNSuspect || it.TrafficScope != "lan_and_wan" {
			t.Fatalf("expected NAS/local false positive cleared for %s, got %+v", mac, it)
		}
	}
	if it := lm[macLanInf]; it.PossibleLocalTransfer || it.TrafficScope != "" {
		t.Fatalf("laninfo source should not be marked PossibleLocalTransfer: %+v", it)
	}

	// Case 2: Whole-router WAN upload is 700 MiB (>= 512 MiB threshold).
	// NAS at 2 GiB exceeds 840 MiB -> PossibleLocalTransfer=true AND PCDNSuspect stays true (qualified).
	// Real PCDN at 700 MiB <= 840 MiB -> PossibleLocalTransfer=false AND PCDNSuspect=true.
	ledger.RecordDelta(macPCDN, 100*mib, 700*mib, "port", now)
	repHigh := ledger.ReportWithWAN(1, nil, 0.80, 512, false, 500*mib, 700*mib)
	hm := byMAC(repHigh)
	if it := hm[macNAS]; !it.PossibleLocalTransfer || !it.PCDNSuspect {
		t.Fatalf("high-WAN NAS should be both possible_local_transfer and pcdn_suspect: %+v", it)
	}
	if it := hm[macPCDN]; it.PossibleLocalTransfer || !it.PCDNSuspect {
		t.Fatalf("real PCDN matching WAN upload should be suspect without local flag: %+v", it)
	}

	// Case 3: Overflow safety with math.MaxUint64 WAN counter.
	repMax := ledger.ReportWithWAN(1, nil, 0.80, 512, false, math.MaxUint64, math.MaxUint64)
	if byMAC(repMax)[macNAS].PossibleLocalTransfer {
		t.Fatal("MaxUint64 wanTx must not overflow and falsely flag PossibleLocalTransfer")
	}

	// Case 4: Incomplete WAN coverage keeps PCDNSuspect set even when wanTx < minUploadMiB.
	repIncomplete := ledger.ReportWithWANCoverage(1, nil, 0.80, 512, false, 200*mib, 50*mib, false)
	if it := byMAC(repIncomplete)[macNAS]; !it.PossibleLocalTransfer || !it.PCDNSuspect {
		t.Fatalf("incomplete WAN coverage must not clear PCDNSuspect: %+v", it)
	}

	// Case 5: Per-device IgnoreHighUpload clears PCDNSuspect while leaving other devices unaffected.
	repIgnored := ledger.ReportWithWAN(1, []model.Device{
		{MAC: macNAS, Alias: "Home NAS", IgnoreHighUpload: true},
		{MAC: macPCDN, Alias: "Other"},
	}, 0.80, 512, false, 500*mib, 700*mib)
	im := byMAC(repIgnored)
	if it := im[macNAS]; it.PCDNSuspect || !it.IgnoreHighUpload {
		t.Fatalf("ignored NAS must clear PCDNSuspect and report IgnoreHighUpload=true: %+v", it)
	}
	if it := im[macPCDN]; !it.PCDNSuspect || it.IgnoreHighUpload {
		t.Fatalf("non-ignored device should keep PCDNSuspect=true: %+v", it)
	}
}

func TestDeviceTrafficLedgerDayRolledAfterCleanSave(t *testing.T) {
	now := time.Date(2026, 12, 28, 23, 55, 0, 0, time.Local)
	l := NewDeviceTrafficLedger(func() time.Time { return now }, 30)
	if rolled := l.RecordDelta("02:aa:bb:cc:dd:01", 100, 200, "wifi", now); rolled {
		t.Fatal("first same-day delta must not report day_rolled")
	}
	flashPath := filepath.Join(t.TempDir(), "dt.json.gz")
	if err := l.Save(flashPath, 1<<20, func(string) (int64, error) { return 64 << 20, nil }, true); err != nil {
		t.Fatal(err)
	}
	if l.Dirty() {
		t.Fatal("expected clean ledger after flash Save")
	}
	nextDay := time.Date(2026, 12, 29, 0, 1, 0, 0, time.Local)
	now = nextDay
	if rolled := l.RecordDelta("02:aa:bb:cc:dd:01", 10, 20, "wifi", nextDay); !rolled {
		t.Fatal("expected day_rolled=true on next day's first traffic even after clean save")
	}
}

func TestDeviceTrafficWANBreakdownAccumulatesAndPersists(t *testing.T) {
	const mac = "02:aa:bb:cc:dd:77"
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.Local)
	now := base
	ledger := NewDeviceTrafficLedger(func() time.Time { return now }, 30)

	ledger.RecordDelta(mac, 10_000, 2_000, "wifi", base)
	if rolled := ledger.RecordWANDelta(mac, 8_000, 500, base); rolled {
		t.Fatal("first record of the day must not report day rollover")
	}
	now = base.Add(24 * time.Hour)
	if rolled := ledger.RecordWANDelta(mac, 1_000, 200, now); !rolled {
		t.Fatal("expected day rollover on the next day's first WAN delta")
	}

	rep := ledger.Report(7, []model.Device{{MAC: mac, Alias: "NAS", Online: true}}, 0.80, 1, true)
	if len(rep.Devices) != 1 {
		t.Fatalf("devices = %d, want 1", len(rep.Devices))
	}
	d := rep.Devices[0]
	if d.RxBytes != 10_000 || d.TxBytes != 2_000 || d.WANRxBytes != 9_000 || d.WANTxBytes != 700 {
		t.Fatalf("WAN breakdown mismatch: %+v", d)
	}
	if len(rep.Daily) != 2 || rep.Daily[0].WANRxBytes != 8_000 || rep.Daily[1].WANRxBytes != 1_000 || rep.Daily[1].WANTxBytes != 200 {
		t.Fatalf("daily WAN breakdown mismatch: %+v", rep.Daily)
	}

	// CSV keeps existing columns and appends the two WAN columns at the end.
	csvBytes := FormatDeviceTrafficCSV(rep)
	rows, err := csv.NewReader(bytes.NewReader(csvBytes[3:])).ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("CSV parse err=%v rows=%d", err, len(rows))
	}
	if len(rows[0]) != 17 || rows[0][15] != "外网下载(字节)" || rows[0][16] != "外网上传(字节)" {
		t.Fatalf("CSV WAN header mismatch: %v", rows[0])
	}
	if rows[1][15] != "9000" || rows[1][16] != "700" {
		t.Fatalf("CSV WAN values mismatch: %v", rows[1])
	}

	// Snapshot round-trip preserves the WAN fields.
	path := filepath.Join(t.TempDir(), "device-traffic.json.gz")
	if err := ledger.Save(path, 0, func(string) (int64, error) { return 20 << 20, nil }, true); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded := NewDeviceTrafficLedger(func() time.Time { return now }, 30)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	rep2 := reloaded.Report(7, nil, 0.80, 1, false)
	if len(rep2.Devices) != 1 || rep2.Devices[0].WANRxBytes != 9_000 || rep2.Devices[0].WANTxBytes != 700 {
		t.Fatalf("WAN fields lost after reload: %+v", rep2.Devices)
	}
	if rep2.Devices[0].RxBytes != 10_000 || rep2.Devices[0].TxBytes != 2_000 {
		t.Fatalf("total fields changed after reload: %+v", rep2.Devices[0])
	}
}
