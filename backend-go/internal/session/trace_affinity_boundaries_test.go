package session

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/soulteary/yunqi/internal/routingref"
	"github.com/stretchr/testify/require"
)

func TestStrictSessionAcquisitionReclaimsIdleExpiredBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewTraceAffinityManagerWithTTL(time.Minute)
		defer manager.Stop()
		for _, key := range []string{"", strings.Repeat("x", 129)} {
			_, err := manager.AcquireStrict(key)
			require.ErrorIs(t, err, ErrStrictSessionUnavailable)
		}
		var missing *StrictLease
		_, bound := missing.Route()
		require.False(t, bound)
		missing.Release()
		ctx := context.WithValue(t.Context(), fixtureContextKey{}, "fixture")
		require.Equal(t, ctx, missing.Context(ctx))

		first, err := manager.AcquireStrict("fixture-expiry")
		require.NoError(t, err)
		_, err = first.Bind(routingref.RouteRef{Kind: "messages"})
		require.ErrorIs(t, err, ErrStrictSessionUnavailable)
		require.Equal(t, ctx, first.Context(ctx))
		_, err = first.Bind(routingref.RouteRef{Kind: "messages", ChannelUID: "route-before-expiry"})
		require.NoError(t, err)
		first.Release()
		time.Sleep(time.Minute + time.Second)
		fresh, err := manager.AcquireStrict("fixture-expiry")
		require.NoError(t, err)
		defer fresh.Release()
		_, bound = fresh.Route()
		require.False(t, bound)
	})
}

type fixtureContextKey struct{}

func TestTraceAffinityPeriodicCleanupAndChannelRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := NewTraceAffinityManagerWithTTL(time.Minute)
		defer manager.Stop()
		removed := routingref.RouteRef{Index: 3, Kind: "chat", ChannelUID: "fixture-disabled-channel"}
		retained := routingref.RouteRef{Index: 5, Kind: "responses", ChannelUID: "fixture-retained-channel"}
		manager.SetPreferredRoute("disabled-user", removed)
		manager.SetPreferredRoute("active-user", retained)
		manager.RemoveByChannel(3)
		_, ok := manager.GetPreferredRoute("disabled-user", "chat")
		require.False(t, ok)
		got, ok := manager.GetPreferredRoute("active-user", "responses")
		require.True(t, ok)
		require.Equal(t, retained, got)
		time.Sleep(5*time.Minute + time.Second)
		synctest.Wait()
		require.Empty(t, manager.GetAll())
	})
}

func TestTraceAffinityMasksIdentifiersAtRuneBoundaries(t *testing.T) {
	for _, tt := range []struct{ raw, masked string }{
		{"", "***"}, {"猫犬虎", "猫***"}, {"甲乙丙丁戊己", "甲乙***己"},
		{"甲乙丙丁戊己庚辛壬癸", "甲乙丙***壬癸"},
		{"甲乙丙丁戊己庚辛壬癸子丑寅卯辰巳午", "甲乙丙丁戊己庚辛***卯辰巳午"},
	} {
		require.Equal(t, tt.masked, maskUserID(tt.raw))
	}
}
