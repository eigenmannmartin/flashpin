package controller

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config holds operator settings. Env var names match the Python operator.
type Config struct {
	PlacementLabelKey   string        // FLASH_PLACEMENT_LABEL_KEY
	PlacementLabelValue string        // FLASH_PLACEMENT_LABEL_VALUE
	WarmGrace           time.Duration // FLASH_WARM_GRACE_SECONDS
	MaxVolumeBytes      int64         // FLASH_MAX_VOLUME_BYTES (0 = no cap)
	ResidentReverify    time.Duration // FLASH_RESIDENT_REVERIFY_SECONDS
	PrewarmGateName     string        // FLASH_PREWARM_GATE_NAME
	GateDeadline        time.Duration // FLASH_GATE_DEADLINE_SECONDS
	VolumeResync        time.Duration // FLASH_RECONCILE_INTERVAL_SECONDS: poll interval while pinned
	PinResync           time.Duration // FLASH_PIN_RECONCILE_INTERVAL_SECONDS: backstop for pins
	MaxWarmAttempts     int32         // FLASH_MAX_WARM_ATTEMPTS
}

func DefaultConfig() Config {
	return Config{
		PlacementLabelKey:   "tier",
		PlacementLabelValue: "ssd",
		WarmGrace:           7 * 24 * time.Hour,
		MaxVolumeBytes:      10 << 40,
		ResidentReverify:    5 * time.Minute,
		PrewarmGateName:     "hpc.unisg.ch/prewarm",
		GateDeadline:        15 * time.Minute,
		VolumeResync:        30 * time.Second,
		PinResync:           2 * time.Minute,
		MaxWarmAttempts:     3,
	}
}

// ConfigFromEnv overlays environment variables onto the defaults.
func ConfigFromEnv() (Config, error) {
	c := DefaultConfig()
	str := func(name string, dst *string) {
		if v := os.Getenv(name); v != "" {
			*dst = v
		}
	}
	var err error
	num := func(name string) (int64, bool) {
		v := os.Getenv(name)
		if v == "" || err != nil {
			return 0, false
		}
		n, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil || n < 0 {
			err = fmt.Errorf("%s: want a non-negative integer, got %q", name, v)
			return 0, false
		}
		return n, true
	}
	secs := func(name string, dst *time.Duration) {
		if n, ok := num(name); ok {
			*dst = time.Duration(n) * time.Second
		}
	}
	str("FLASH_PLACEMENT_LABEL_KEY", &c.PlacementLabelKey)
	str("FLASH_PLACEMENT_LABEL_VALUE", &c.PlacementLabelValue)
	str("FLASH_PREWARM_GATE_NAME", &c.PrewarmGateName)
	secs("FLASH_WARM_GRACE_SECONDS", &c.WarmGrace)
	secs("FLASH_RESIDENT_REVERIFY_SECONDS", &c.ResidentReverify)
	secs("FLASH_GATE_DEADLINE_SECONDS", &c.GateDeadline)
	secs("FLASH_RECONCILE_INTERVAL_SECONDS", &c.VolumeResync)
	secs("FLASH_PIN_RECONCILE_INTERVAL_SECONDS", &c.PinResync)
	if n, ok := num("FLASH_MAX_VOLUME_BYTES"); ok {
		c.MaxVolumeBytes = n
	}
	if n, ok := num("FLASH_MAX_WARM_ATTEMPTS"); ok {
		c.MaxWarmAttempts = int32(n)
	}
	return c, err
}
