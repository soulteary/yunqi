package autopilot

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type newApiFixtureTransport func(*http.Request) (*http.Response, error)

func (f newApiFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type newApiFixtureReadError struct{ error }

func (e newApiFixtureReadError) Read([]byte) (int, error) { return 0, e.error }
func (newApiFixtureReadError) Close() error               { return nil }

func TestNewAPIAdapterReportsRequestConstructionAndReadErrors(t *testing.T) {
	const url = "https://fixture-newapi.invalid"
	var requests int
	brokenResponse := errors.New("fixture response interrupted")
	adapter := &NewApiAdapter{HTTPClient: &http.Client{
		Transport: newApiFixtureTransport(func(*http.Request) (*http.Response, error) {
			requests++
			return &http.Response{StatusCode: http.StatusOK, Body: newApiFixtureReadError{brokenResponse}}, nil
		}),
	}}
	ctx := t.Context()
	require.ErrorContains(t, adapter.doRequest(ctx, http.MethodPost, url, "/fixture", "", "", "", make(chan bool), nil), "序列化请求体失败")
	_, err := adapter.FetchModels(ctx, url+"/%zz", "", "", "")
	require.ErrorContains(t, err, "构造请求失败")
	require.Zero(t, requests)
	_, err = adapter.FetchGroupModels(ctx, url, "", "", "", "fixture group")
	require.ErrorIs(t, err, brokenResponse)
	require.Contains(t, err.Error(), "读取响应失败")
	require.Equal(t, 1, requests)
}

func TestNewAPIAdapterHandlesEmptyAndUnexpectedResults(t *testing.T) {
	const url = "https://fixture-newapi.invalid"
	var calls []string
	adapter := &NewApiAdapter{HTTPClient: &http.Client{
		Transport: newApiFixtureTransport(func(req *http.Request) (*http.Response, error) {
			calls = append(calls, req.URL.RequestURI())
			body := `{"success":true,"data":{}}`
			switch req.URL.Path {
			case "/api/user/models":
				body = `{"success":false}`
			case "/api/token/7/key":
				body = `{"success":true,"data":{"key":"fixture-***"}}`
			case "/api/token/8":
				body = `{"success":false,"message":"fixture deletion denied"}`
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}}
	ctx := t.Context()
	tokens, err := adapter.ListTokens(ctx, url, "fixture-token", "", "", 0, 0)
	require.NoError(t, err)
	require.Empty(t, tokens)
	require.Equal(t, []string{"/api/token/?p=1&size=100"}, calls)
	_, err = adapter.FetchModels(ctx, url, "fixture-token", "", "")
	require.ErrorContains(t, err, "未知错误")
	_, err = adapter.GetTokenKey(ctx, url, "fixture-token", "", "", 7)
	require.ErrorContains(t, err, "仍返回掩码 key")
	require.ErrorContains(t, adapter.DeleteToken(ctx, url, "fixture-token", "", "", 8), "fixture deletion denied")
	beforeInvalid := len(calls)
	require.ErrorContains(t, adapter.DeleteToken(ctx, url, "fixture-token", "", "", 0), "tokenID 必须大于 0")
	require.Len(t, calls, beforeInvalid)
}

func TestNewAPIAdapterKeepsGroupBoundKeyWhenReadbackIsIncomplete(t *testing.T) {
	const name, group = "fixture-provider-key", "fixture-group"
	const tokenID = 37
	for _, test := range []struct {
		name, createdKey, listedKey, listedGroup, wantKey, wantError string
	}{
		{name: "readback supplies key and group", listedKey: "fixture-list", listedGroup: group, wantKey: "sk-fixture-list"},
		{name: "readback verifies group for creation key", createdKey: "fixture-created", listedGroup: group, wantKey: "sk-fixture-created"},
		{name: "confirmed group cannot supply a key", listedGroup: group, wantError: "无法取回 key 明文"},
		{name: "readback has a different group", createdKey: "fixture-created", listedGroup: "fixture-unrelated", wantError: "无法确认"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var count int
			const url = "https://fixture-newapi.invalid"
			adapter := &NewApiAdapter{HTTPClient: &http.Client{
				Transport: newApiFixtureTransport(func(req *http.Request) (*http.Response, error) {
					require.Equal(t, "/api/token/", req.URL.Path)
					count++
					body := `{"success":true,"data":{"items":[]}}`
					switch count {
					case 1:
						require.Equal(t, http.MethodGet, req.Method)
					case 2:
						require.Equal(t, http.MethodPost, req.Method)
						body = `{"success":true,"data":{"id":37,"key":"` + test.createdKey + `"}}`
					case 3:
						require.Equal(t, http.MethodGet, req.Method)
						body = `{"success":true,"data":{"items":[{"id":37,"name":"` + name + `","group":"` + test.listedGroup + `","key":"` + test.listedKey + `"}]}}`
					default:
						t.Fatalf("unexpected follow-up request %d", count)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
				}),
			}}
			id, key, reused, finalName, err := adapter.ProvisionKey(t.Context(), url, "fixture-token", "", "", NewApiProvisionOptions{Name: name, Group: group})
			if test.wantError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, test.wantError)
			}
			require.Equal(t, tokenID, id)
			require.Equal(t, test.wantKey, key)
			require.False(t, reused)
			require.Equal(t, name, finalName)
			require.Equal(t, 3, count)
		})
	}
}
