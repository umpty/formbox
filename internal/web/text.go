package web

import (
	"fmt"
	"time"
)

const kibi = 1024

func size(count int64) string {
	switch {
	case count < kibi:
		return fmt.Sprintf("%d B", count)
	case count < kibi*kibi:
		return fmt.Sprintf("%.1f KiB", float64(count)/kibi)
	case count < kibi*kibi*kibi:
		return fmt.Sprintf("%.1f MiB", float64(count)/(kibi*kibi))
	default:
		return fmt.Sprintf("%.1f GiB", float64(count)/(kibi*kibi*kibi))
	}
}

func machineTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func clockTime(at time.Time) string { return at.UTC().Format("2006-01-02 15:04 UTC") }

func number(count int64, one, many string) string {
	if count == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", count, many)
}
