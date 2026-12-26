package send

import "time"

// AllWaits are the times between attempts.
func AllWaits() []time.Duration { return waits() }
