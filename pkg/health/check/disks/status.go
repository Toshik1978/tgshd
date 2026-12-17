package disks

import (
	"maps"
	"slices"
	"time"
)

// DriveStatus is what the check knows of one drive for the status reports
// (/disks, the one-shot CLI and the weekly summary). It is built from the
// baseline and the values of the drive's last successful read.
type DriveStatus struct {
	Serial string
	Model  string
	Bus    Bus
	// Transport is nvme, sata, sas, usb or other; empty for a baseline stored
	// before it was recorded.
	Transport string
	// Node is the device node the drive was last read from.
	Node string
	// Health is the last read's SMART verdict: ok, failing or unknown.
	Health string
	// LastReadAt is the last successful read.
	LastReadAt time.Time
	// AsleepSince is the first run that found the drive asleep since its last
	// read; zero when it is not.
	AsleepSince time.Time
	// UnreadableSince is the first failed read since the last successful one;
	// zero when the drive is readable.
	UnreadableSince time.Time

	// Temperature, Wear (percent used), Spare and SpareThreshold (the drive's
	// own) are from the last successful read, also one before a restart; nil when
	// the drive reported no such value.
	Temperature    *int
	Wear           *int
	Spare          *int
	SpareThreshold *int
	// WearLimit and SpareFloor are the configured limits Wear and Spare are
	// judged against.
	WearLimit  int
	SpareFloor int

	// SelfTestNewest is the newest finished self-test, nil when none is known.
	SelfTestNewest *SelfTestNewest
	// SelfTestNewestAge is how long before the last read the newest finished
	// self-test ran. It is power-on time (the drive's lifetime hours then
	// and now), not calendar time: a drive that was off for a while ages
	// less. Nil when either hour count is unknown.
	SelfTestNewestAge *time.Duration
	// SelfTestPassObserved is false while no pass has been newly observed
	// since the drive was first seen: a pass in the log adopted at first
	// sighting may be old, so SelfTestPassAge then counts from first sight.
	SelfTestPassObserved bool
	// SelfTestPassAge is the calendar time since the last observed pass, or
	// since the drive was first seen when none was.
	SelfTestPassAge time.Duration
	// SelfTestReadable is false when the drive's self-test log is not
	// recognised, or has not been read yet: it is not judged (FR-012).
	SelfTestReadable bool
	// SelfTestFormat is ok or unsupported; empty until the log has been read
	// (a baseline from before a restart), which is not "unreadable".
	SelfTestFormat SelfTestFormat
}

// lastValues are the readings of a drive's last successful read. They are kept
// in the baseline, so the status has them right after a restart; a field is
// nil when the read lacked the value.
type lastValues struct {
	Temperature    *int   `json:"temperature,omitempty"`
	Wear           *int   `json:"wear,omitempty"`
	Spare          *int   `json:"spare,omitempty"`
	SpareThreshold *int   `json:"spare_threshold,omitempty"`
	PowerOnHours   *int64 `json:"power_on_hours,omitempty"`
}

// noteValues remembers the values of a successful read; a value the read
// lacked is forgotten, so it is never shown stale.
func (b *baseline) noteValues(rep *Report) {
	v := lastValues{
		Temperature: copyInt(rep.Temperature), Wear: copyInt(rep.PercentageUsed),
		Spare: copyInt(rep.AvailableSpare), SpareThreshold: copyInt(rep.SpareThreshold),
	}
	if v.Temperature != nil && !plausibleTemp(*v.Temperature) {
		v.Temperature = nil
	}
	if rep.PowerOnHours != nil {
		h := *rep.PowerOnHours
		v.PowerOnHours = &h
	}
	b.data.LastValues = v
}

func copyInt(v *int) *int {
	if v == nil {
		return nil
	}
	c := *v

	return &c
}

// Status returns the status of every drive that is not retired, sorted by
// serial. The result shares nothing with the check.
func (c *Check) Status() []DriveStatus {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	out := make([]DriveStatus, 0, len(c.bases))
	for _, serial := range slices.Sorted(maps.Keys(c.bases)) {
		b := c.bases[serial]
		if b.retired {
			continue
		}
		last := &b.data.LastValues
		s := DriveStatus{
			Serial: b.serial, Model: b.model, Bus: Bus(b.bus),
			Transport: b.data.Transport, Node: b.data.Node, Health: b.data.Health,
			LastReadAt:      b.lastSeen,
			AsleepSince:     unixTime(b.data.AsleepSince),
			UnreadableSince: unixTime(b.data.UnreadableSince),
			Temperature:     copyInt(last.Temperature), Wear: copyInt(last.Wear),
			Spare: copyInt(last.Spare), SpareThreshold: copyInt(last.SpareThreshold),
			WearLimit: c.cfg.WearPercent, SpareFloor: c.cfg.SpareFloorPercent,
			SelfTestPassAge:      SelfTestAge(b.data.SelfTestOKAt, b.firstSeen, now),
			SelfTestReadable:     b.data.SelfTestFormat == SelfTestFormatOK,
			SelfTestFormat:       b.data.SelfTestFormat,
			SelfTestPassObserved: b.data.SelfTestOKAt > 0,
		}
		if n := b.data.SelfTestNewest; n != nil {
			cp := *n
			s.SelfTestNewest = &cp
			s.SelfTestNewestAge = newestAge(n.Hours, last.PowerOnHours, Bus(b.bus) == BusATA)
		}
		out = append(out, s)
	}

	return out
}

// newestAge is the power-on time between a test at hours and the drive's
// current hours; nil when either is unknown or the result is negative. The
// hours of an ATA test (ata) are 16 bits and wrap at 65536, so once the
// drive is past that they are compared modulo 65536.
func newestAge(hours int64, now *int64, ata bool) *time.Duration {
	if hours <= 0 || now == nil {
		return nil
	}
	d := *now - hours
	if ata && *now >= ataSelfTestHoursWrap {
		d %= ataSelfTestHoursWrap
		if d < 0 {
			d += ataSelfTestHoursWrap
		}
	}
	if d < 0 {
		return nil
	}
	age := time.Duration(d) * time.Hour

	return &age
}
