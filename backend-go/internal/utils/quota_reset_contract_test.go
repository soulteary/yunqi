package utils

import (
	"testing"
	"time"
)

func TestQuotaRecoveryTimeNormalizesExplicitVendorTime(t *testing.T) {
	local := time.Date(2026, 12, 5, 6, 30, 0, 0, time.Local).Format(time.RFC3339)
	for _, tc := range []struct{ message, want string }{
		{"Quota will reset at 2026-12-05T06:30:00Z.", "2026-12-05T06:30:00Z"},
		{"Quota reset time: 2026-12-05 06:30:00 +0800 CST", "2026-12-05T06:30:00+08:00"},
		{"Usage resets at 2026-12-05 06:30:00 +08:00", "2026-12-05T06:30:00+08:00"},
		{"usage reset is 2026-12-05 06:30:00", local},
		{"Quota will reset at 2026-02-30 06:30:00", ""},
		{"Quota resets in an hour", ""},
	} {
		if got := ExtractQuotaRecoverAt(tc.message); got != tc.want {
			t.Errorf("quota reset for %q = %q, want %q", tc.message, got, tc.want)
		}
	}
}
