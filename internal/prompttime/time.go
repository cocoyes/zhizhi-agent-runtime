// Package prompttime shares one time reference across a run and its search rounds.
package prompttime

import (
	"context"
	"time"
)

type key struct{}

func WithTime(ctx context.Context, now time.Time) context.Context {
	return context.WithValue(ctx, key{}, now)
}

// Now uses a validated location name only. Never interpolate raw metadata
// into a system message. UTC is the fallback for standalone web searches.
func Now(ctx context.Context, metadata map[string]any) time.Time {
	if now, ok := ctx.Value(key{}).(time.Time); ok {
		return now
	}
	zone, _ := metadata["timezone"].(string)
	return At(time.Now(), zone, "UTC")
}

func At(now time.Time, zone, fallback string) time.Time {
	if zone != "" {
		if loc, err := time.LoadLocation(zone); err == nil {
			return now.In(loc)
		}
	}
	if loc, err := time.LoadLocation(fallback); err == nil {
		return now.In(loc)
	}
	return now.UTC()
}

func Format(now time.Time) string {
	return "Current date and time: " + now.Format(time.DateTime) + ". Use this as the reference for relative dates and times."
}
