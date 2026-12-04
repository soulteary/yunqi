package autopilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/soulteary/yunqi/internal/config"
	"github.com/soulteary/yunqi/internal/httpbridge"
	"github.com/stretchr/testify/require"
)

func TestNewAPIProvisionRollsBackCreatedTokenWhenLocalBindingFails(t *testing.T) {
	const uid, accessToken = "fixture-newapi-rollback", "fixture-provision-secret"
	for _, test := range []struct {
		name   string
		detail string
	}{
		{"closed subscription database", "database is closed"},
		{"removed merge target", "合并目标渠道已失效"},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newSubTestDB(t)
			store, err := NewSubscriptionStoreWithDB(db)
			require.NoError(t, err)
			var beforeCreateReply func()
			var created, deleted atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/user/self", func(w http.ResponseWriter, r *http.Request) {
				writeEnvelope(w, true, NewApiUserSelf{ID: 7, Username: "fixture-user"}, "")
			})
			mux.HandleFunc("GET /api/user/self/groups", func(w http.ResponseWriter, r *http.Request) {
				writeEnvelope(w, true, map[string]NewApiGroupInfo{"default": {Ratio: 1.0}}, "")
			})
			mux.HandleFunc("GET /api/user/models", func(w http.ResponseWriter, r *http.Request) {
				writeEnvelope(w, true, []string{"fixture-model"}, "")
			})
			mux.HandleFunc("GET /api/token/{$}", func(w http.ResponseWriter, r *http.Request) {
				writeEnvelope(w, true, newApiTokenListData{}, "")
			})
			mux.HandleFunc("POST /api/token/{$}", func(w http.ResponseWriter, r *http.Request) {
				var req NewApiCreateTokenRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				created.Add(1)
				if beforeCreateReply != nil {
					beforeCreateReply()
				}
				writeEnvelope(w, true, NewApiToken{ID: 101, Key: "fixture-created-key", Name: req.Name, Group: req.Group}, "")
			})
			mux.HandleFunc("DELETE /api/token/101", func(w http.ResponseWriter, r *http.Request) {
				deleted.Add(1)
				writeEnvelope(w, true, nil, "")
			})
			site := httptest.NewServer(mux)
			t.Cleanup(site.Close)
			cfg := config.Config{}
			if test.name == "removed merge target" {
				cfg.Upstream = []config.UpstreamConfig{{Name: "fixture-target", BaseURL: site.URL, APIKeys: []string{"fixture-existing-key"}}}
			}
			manager, cleanup := createTestConfigManager(t, cfg)
			t.Cleanup(cleanup)
			if len(cfg.Upstream) == 0 {
				require.NoError(t, db.Close())
			} else {
				beforeCreateReply = func() {
					next := manager.GetConfig()
					next.Upstream = nil
					manager.ReloadFromMemory(&next)
				}
			}
			handler := httpbridge.Handler(setupNewApiRouter(t, &NewApiRouteDeps{Store: store, CfgManager: manager}))
			body, err := json.Marshal(NewApiProvisionRequest{
				SubscriptionUID: uid, DisplayName: "Fixture", BaseURL: site.URL, AccessToken: accessToken,
				ChannelKind: "messages", ProvisionGroup: "default", ProvisionKeyName: "fixture-provision-key",
			})
			require.NoError(t, err)
			response := requestNewAPIContract(t, handler, http.MethodPost, "/api/subscriptions/newapi/provision", string(body), http.StatusInternalServerError)
			require.Contains(t, response.Body.String(), test.detail)
			require.NotContains(t, response.Body.String(), accessToken)
			require.NotContains(t, response.Body.String(), "fixture-created-key")
			require.EqualValues(t, 1, created.Load())
			require.EqualValues(t, 1, deleted.Load())
			require.Nil(t, store.Get(uid))
			require.Empty(t, manager.GetConfig().Upstream)
		})
	}
}
