package tracker

import (
	"time"

	monitorstate "github.com/iagopiresdev/spotter/internal/monitor"
)

func expectedPerSKUCadence(sku SKU, interval time.Duration, pokemonCenterSKUCount int) time.Duration {
	if sku.Retailer != "pokemoncenter_us" || pokemonCenterSKUCount <= 1 || interval <= 0 {
		return interval
	}
	count := time.Duration(pokemonCenterSKUCount)
	const maximumDuration = time.Duration(1<<63 - 1)
	if interval > maximumDuration/count {
		return maximumDuration
	}
	return interval * count
}

func startupScheduleWait(persistedWait, interval time.Duration, failures int) time.Duration {
	if persistedWait <= 0 || persistedWait > maximumStartupScheduleWait() {
		return 0
	}
	if failures == 0 && interval > 0 && persistedWait > interval {
		return interval
	}
	return persistedWait
}

func maximumStartupScheduleWait() time.Duration {
	return monitorstate.MaximumScheduledCadence
}
