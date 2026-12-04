package config

import (
	"slices"
	"testing"
	"time"
)

type channelConfigContract struct {
	kind             string
	add              func(*ConfigManager, UpstreamConfig, ...string) error
	update           func(*ConfigManager, int, UpstreamUpdate) (bool, error)
	remove           func(*ConfigManager, int) (*UpstreamConfig, error)
	current          func(*ConfigManager) (*UpstreamConfig, error)
	currentWithIndex func(*ConfigManager) (*UpstreamConfig, int, error)
	reorder          func(*ConfigManager, []int, ...[]int) error
	setStatus        func(*ConfigManager, int, string) error
	promote          func(*ConfigManager, int, time.Duration) error
	promoted         func(*ConfigManager) (int, bool)
	addKey           func(*ConfigManager, int, string) error
	removeKey        func(*ConfigManager, int, string) error
	moveKeyFirst     func(*ConfigManager, int, string) error
	moveKeyLast      func(*ConfigManager, int, string) error
}

var channelConfigContracts = []channelConfigContract{
	{
		kind:             "Messages",
		add:              (*ConfigManager).AddUpstream,
		update:           (*ConfigManager).UpdateUpstream,
		remove:           (*ConfigManager).RemoveUpstream,
		current:          (*ConfigManager).GetCurrentUpstream,
		currentWithIndex: (*ConfigManager).GetCurrentUpstreamWithIndex,
		reorder:          (*ConfigManager).ReorderUpstreams,
		setStatus:        (*ConfigManager).SetChannelStatus,
		promote:          (*ConfigManager).SetChannelPromotion,
		promoted:         (*ConfigManager).GetPromotedChannel,
		addKey:           (*ConfigManager).AddAPIKey,
		removeKey:        (*ConfigManager).RemoveAPIKey,
		moveKeyFirst:     (*ConfigManager).MoveAPIKeyToTop,
		moveKeyLast:      (*ConfigManager).MoveAPIKeyToBottom,
	},
	{
		kind:             "Chat",
		add:              (*ConfigManager).AddChatUpstream,
		update:           (*ConfigManager).UpdateChatUpstream,
		remove:           (*ConfigManager).RemoveChatUpstream,
		current:          (*ConfigManager).GetCurrentChatUpstream,
		currentWithIndex: (*ConfigManager).GetCurrentChatUpstreamWithIndex,
		reorder:          (*ConfigManager).ReorderChatUpstreams,
		setStatus:        (*ConfigManager).SetChatChannelStatus,
		promote:          (*ConfigManager).SetChatChannelPromotion,
		promoted:         (*ConfigManager).GetPromotedChatChannel,
		addKey:           (*ConfigManager).AddChatAPIKey,
		removeKey:        (*ConfigManager).RemoveChatAPIKey,
		moveKeyFirst:     (*ConfigManager).MoveChatAPIKeyToTop,
		moveKeyLast:      (*ConfigManager).MoveChatAPIKeyToBottom,
	},
	{
		kind:             "Responses",
		add:              (*ConfigManager).AddResponsesUpstream,
		update:           (*ConfigManager).UpdateResponsesUpstream,
		remove:           (*ConfigManager).RemoveResponsesUpstream,
		current:          (*ConfigManager).GetCurrentResponsesUpstream,
		currentWithIndex: (*ConfigManager).GetCurrentResponsesUpstreamWithIndex,
		reorder:          (*ConfigManager).ReorderResponsesUpstreams,
		setStatus:        (*ConfigManager).SetResponsesChannelStatus,
		promote:          (*ConfigManager).SetResponsesChannelPromotion,
		promoted:         (*ConfigManager).GetPromotedResponsesChannel,
		addKey:           (*ConfigManager).AddResponsesAPIKey,
		removeKey:        (*ConfigManager).RemoveResponsesAPIKey,
		moveKeyFirst:     (*ConfigManager).MoveResponsesAPIKeyToTop,
		moveKeyLast:      (*ConfigManager).MoveResponsesAPIKeyToBottom,
	},
	{
		kind:             "Gemini",
		add:              (*ConfigManager).AddGeminiUpstream,
		update:           (*ConfigManager).UpdateGeminiUpstream,
		remove:           (*ConfigManager).RemoveGeminiUpstream,
		current:          (*ConfigManager).GetCurrentGeminiUpstream,
		currentWithIndex: (*ConfigManager).GetCurrentGeminiUpstreamWithIndex,
		reorder:          (*ConfigManager).ReorderGeminiUpstreams,
		setStatus:        (*ConfigManager).SetGeminiChannelStatus,
		promote:          (*ConfigManager).SetGeminiChannelPromotion,
		promoted:         (*ConfigManager).GetPromotedGeminiChannel,
		addKey:           (*ConfigManager).AddGeminiAPIKey,
		removeKey:        (*ConfigManager).RemoveGeminiAPIKey,
		moveKeyFirst:     (*ConfigManager).MoveGeminiAPIKeyToTop,
		moveKeyLast:      (*ConfigManager).MoveGeminiAPIKeyToBottom,
	},
	{
		kind:             "Images",
		add:              (*ConfigManager).AddImagesUpstream,
		update:           (*ConfigManager).UpdateImagesUpstream,
		remove:           (*ConfigManager).RemoveImagesUpstream,
		current:          (*ConfigManager).GetCurrentImagesUpstream,
		currentWithIndex: (*ConfigManager).GetCurrentImagesUpstreamWithIndex,
		reorder:          (*ConfigManager).ReorderImagesUpstreams,
		setStatus:        (*ConfigManager).SetImagesChannelStatus,
		promote:          (*ConfigManager).SetImagesChannelPromotion,
		promoted:         (*ConfigManager).GetPromotedImagesChannel,
		addKey:           (*ConfigManager).AddImagesAPIKey,
		removeKey:        (*ConfigManager).RemoveImagesAPIKey,
		moveKeyFirst:     (*ConfigManager).MoveImagesAPIKeyToTop,
		moveKeyLast:      (*ConfigManager).MoveImagesAPIKeyToBottom,
	},
	{
		kind:             "Vectors",
		add:              (*ConfigManager).AddVectorsUpstream,
		update:           (*ConfigManager).UpdateVectorsUpstream,
		remove:           (*ConfigManager).RemoveVectorsUpstream,
		current:          (*ConfigManager).GetCurrentVectorsUpstream,
		currentWithIndex: (*ConfigManager).GetCurrentVectorsUpstreamWithIndex,
		reorder:          (*ConfigManager).ReorderVectorsUpstreams,
		setStatus:        (*ConfigManager).SetVectorsChannelStatus,
		promote:          (*ConfigManager).SetVectorsChannelPromotion,
		promoted:         (*ConfigManager).GetPromotedVectorsChannel,
		addKey:           (*ConfigManager).AddVectorsAPIKey,
		removeKey:        (*ConfigManager).RemoveVectorsAPIKey,
		moveKeyFirst:     (*ConfigManager).MoveVectorsAPIKeyToTop,
		moveKeyLast:      (*ConfigManager).MoveVectorsAPIKeyToBottom,
	},
}

func TestChannelConfigSelectionFollowsAdministrativeStatus(t *testing.T) {
	for _, api := range channelConfigContracts {
		t.Run(api.kind, func(t *testing.T) {
			cm := newTestConfigManager(t, "{}")
			if _, err := api.current(cm); err == nil {
				t.Fatal("selected a channel from an empty configuration")
			}
			if _, _, err := api.currentWithIndex(cm); err == nil {
				t.Fatal("selected an index from an empty configuration")
			}
			addContractChannels(t, cm, api)

			requireConfigSuccess(t, api.setStatus(cm, 0, "DISABLED"))
			requireSelectedChannel(t, cm, api, 1, "https://standby.example.test")
			requireConfigSuccess(t, api.setStatus(cm, 1, "suspended"))
			requireSelectedChannel(t, cm, api, 0, "https://primary.example.test")

			requireConfigError(t, api.setStatus(cm, 3, "active"))
			requireConfigError(t, api.setStatus(cm, 0, "unknown"))
			if got := cm.GetUpstreamByIndex(api.kind, 0); got.Status != "disabled" {
				t.Fatalf("invalid update changed status: %q", got.Status)
			}
		})
	}
}

func addContractChannels(t *testing.T, cm *ConfigManager, api channelConfigContract) {
	t.Helper()
	for _, url := range []string{"https://standby.example.test", "https://primary.example.test"} {
		requireConfigSuccess(t, api.add(cm, UpstreamConfig{BaseURL: url, APIKeys: []string{"alpha", "beta", "gamma"}}))
	}
}

func requireSelectedChannel(t *testing.T, cm *ConfigManager, api channelConfigContract, index int, url string) {
	t.Helper()
	channel, actualIndex, err := api.currentWithIndex(cm)
	if err != nil || channel == nil || actualIndex != index || channel.BaseURL != url {
		t.Fatalf("selected index %d with error %v, want index %d at %s", actualIndex, err, index, url)
	}
	channel, err = api.current(cm)
	if err != nil || channel == nil || channel.BaseURL != url {
		t.Fatalf("current channel did not select %s: %v", url, err)
	}
}

func TestChannelConfigPromotionFollowsStatusAndMovesBetweenChannels(t *testing.T) {
	for _, api := range channelConfigContracts {
		t.Run(api.kind, func(t *testing.T) {
			cm := newTestConfigManager(t, "{}")
			addContractChannels(t, cm, api)
			requirePromotion(t, cm, api, -1)
			requireConfigError(t, api.promote(cm, -1, time.Hour))
			requireConfigSuccess(t, api.promote(cm, 0, time.Hour))
			requirePromotion(t, cm, api, 0)

			requireConfigSuccess(t, api.promote(cm, 1, time.Hour))
			requirePromotion(t, cm, api, 1)
			if first := cm.GetUpstreamByIndex(api.kind, 0); first.PromotionUntil != nil {
				t.Fatal("moving the promotion kept its previous expiry")
			}

			requireConfigSuccess(t, api.setStatus(cm, 1, "disabled"))
			requirePromotion(t, cm, api, -1)
			requireConfigSuccess(t, api.setStatus(cm, 1, "ACTIVE"))
			requirePromotion(t, cm, api, 1)
			requireConfigSuccess(t, api.setStatus(cm, 1, "suspended"))
			requirePromotion(t, cm, api, -1)
			if second := cm.GetUpstreamByIndex(api.kind, 1); second.PromotionUntil != nil {
				t.Fatal("suspended channel kept its promotion")
			}
			requireConfigSuccess(t, api.setStatus(cm, 1, "ACTIVE"))
			requireConfigSuccess(t, api.promote(cm, 1, time.Hour))
			requireConfigSuccess(t, api.promote(cm, 1, 0))
			requirePromotion(t, cm, api, -1)
		})
	}
}

func requirePromotion(t *testing.T, cm *ConfigManager, api channelConfigContract, want int) {
	t.Helper()
	if index, present := api.promoted(cm); index != want || present != (want >= 0) {
		t.Fatalf("promoted channel = %d, %t; want %d", index, present, want)
	}
}

func TestChannelConfigEditingPreservesIdentityAndPartialOrder(t *testing.T) {
	for _, api := range channelConfigContracts {
		t.Run(api.kind, func(t *testing.T) {
			cm := newTestConfigManager(t, "{}")
			// This test checks indexes in the in-memory view between management calls.
			cm.CloseWatcher()
			addContractChannels(t, cm, api)
			first := cm.GetUpstreamByIndex(api.kind, 0)
			second := cm.GetUpstreamByIndex(api.kind, 1)
			requireConfigError(t, api.reorder(cm, nil))
			requireConfigError(t, api.reorder(cm, []int{0, 0}))
			requireConfigError(t, api.reorder(cm, []int{2}))
			requireConfigError(t, api.reorder(cm, []int{1}, []int{9, 10}))
			requireConfigSuccess(t, api.reorder(cm, []int{1}, []int{9}))
			if got := cm.GetUpstreamByIndex(api.kind, 1); got.Priority != 9 {
				t.Fatalf("reordered channel priority = %d, want 9", got.Priority)
			}
			if got := cm.GetUpstreamByIndex(api.kind, 0); got.Priority != first.Priority {
				t.Fatalf("untouched channel priority = %d, want %d", got.Priority, first.Priority)
			}

			description := "Revised channel description"
			_, err := api.update(cm, 1, UpstreamUpdate{Description: &description})
			requireConfigSuccess(t, err)
			if got := cm.GetUpstreamByIndex(api.kind, 1); got.Description != description || got.ChannelUID != second.ChannelUID {
				t.Fatal("channel update did not preserve its UID and apply the description")
			}
			_, err = api.remove(cm, 2)
			requireConfigError(t, err)
			removed, err := api.remove(cm, 0)
			requireConfigSuccess(t, err)
			if removed == nil || removed.ChannelUID != first.ChannelUID {
				t.Fatal("deleted channel did not return the removed record")
			}
			requireSelectedChannel(t, cm, api, 0, second.BaseURL)
		})
	}
}

func TestChannelCredentialsRetainOrderAndHistory(t *testing.T) {
	for _, api := range channelConfigContracts {
		t.Run(api.kind, func(t *testing.T) {
			cm := newTestConfigManager(t, "{}")
			addContractChannels(t, cm, api)
			requireConfigError(t, api.addKey(cm, -1, "delta"))
			requireConfigError(t, api.removeKey(cm, -1, "delta"))
			requireConfigError(t, api.moveKeyFirst(cm, -1, "delta"))
			requireConfigError(t, api.moveKeyLast(cm, -1, "delta"))
			requireConfigError(t, api.addKey(cm, 0, "alpha"))
			requireConfigError(t, api.removeKey(cm, 0, "absent"))
			requireConfigSuccess(t, api.moveKeyFirst(cm, 0, "absent"))
			requireConfigSuccess(t, api.moveKeyLast(cm, 0, "absent"))
			requireChannelKeys(t, cm, api, []string{"alpha", "beta", "gamma"}, nil)

			requireConfigSuccess(t, api.moveKeyFirst(cm, 0, "gamma"))
			requireChannelKeys(t, cm, api, []string{"gamma", "alpha", "beta"}, nil)
			requireConfigSuccess(t, api.moveKeyLast(cm, 0, "gamma"))
			requireChannelKeys(t, cm, api, []string{"alpha", "beta", "gamma"}, nil)

			requireConfigSuccess(t, api.removeKey(cm, 0, "beta"))
			requireChannelKeys(t, cm, api, []string{"alpha", "gamma"}, []string{"beta"})
			requireConfigSuccess(t, api.addKey(cm, 0, "beta"))
			requireChannelKeys(t, cm, api, []string{"alpha", "gamma", "beta"}, nil)
		})
	}
}

func requireChannelKeys(t *testing.T, cm *ConfigManager, api channelConfigContract, current, history []string) {
	t.Helper()
	got := cm.GetUpstreamByIndex(api.kind, 0)
	if !slices.Equal(got.APIKeys, current) || !slices.Equal(got.HistoricalAPIKeys, history) {
		t.Fatalf("keys/history = %v/%v, want %v/%v", got.APIKeys, got.HistoricalAPIKeys, current, history)
	}
}

func requireConfigSuccess(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireConfigError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("invalid configuration change was accepted")
	}
}
