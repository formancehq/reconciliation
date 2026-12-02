package service

import "time"

// WithPortClock replaces time.Now.
func WithPortClock(now func() time.Time) PortOption { return func(s *PortService) { s.now = now } }
