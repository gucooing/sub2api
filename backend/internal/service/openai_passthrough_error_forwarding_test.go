package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIGatewayService_APIKeyPassthrough_AppliesErrorPassthroughRules(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("passthrough_body=true preserves structured type/code/param and honors skip_monitoring", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))

		ruleSvc := &ErrorPassthroughService{}
		ruleSvc.setLocalCache([]*model.ErrorPassthroughRule{
			{
				ID:              1,
				Name:            "openai-400-passthrough",
				Enabled:         true,
				Priority:        1,
				ErrorCodes:      []int{http.StatusBadRequest},
				Keywords:        []string{"previous_response_not_found"},
				MatchMode:       model.MatchModeAny,
				Platforms:       []string{PlatformOpenAI},
				PassthroughCode: true,
				PassthroughBody: true,
				SkipMonitoring:  true,
			},
		})
		BindErrorPassthroughService(c, ruleSvc)

		svc := &OpenAIGatewayService{
			cfg: &config.Config{Gateway: config.GatewayConfig{ForceCodexCLI: false}},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header: http.Header{
					"Content-Type": []string{"application/json"},
					"Server":       []string{"internal-upstream"},
				},
				Body: io.NopCloser(strings.NewReader(
					`{"error":{"message":"Previous response not found.","type":"invalid_request_error","code":"previous_response_not_found","param":"previous_response_id","internal_secret":"drop-me"},"debug":{"x":1}}`,
				)),
			}},
		}
		account := &Account{
			ID: 204, Name: "openai-pt-rule", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.example.test"},
			Extra:       map[string]any{"openai_passthrough": true}, Status: StatusActive, Schedulable: true,
		}

		_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hi"}`))
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)

		body := rec.Body.String()
		require.Equal(t, "invalid_request_error", gjson.Get(body, "error.type").String())
		require.Equal(t, "previous_response_not_found", gjson.Get(body, "error.code").String())
		require.Equal(t, "previous_response_id", gjson.Get(body, "error.param").String())
		require.Equal(t, "Previous response not found.", gjson.Get(body, "error.message").String())
		require.False(t, gjson.Get(body, "error.internal_secret").Exists())
		require.False(t, gjson.Get(body, "debug").Exists())
		require.Empty(t, rec.Header().Values("Server"))
		skipVal, ok := c.Get(OpsSkipPassthroughKey)
		require.True(t, ok)
		require.Equal(t, true, skipVal)
	})

	t.Run("custom message rule overrides invalid_encrypted_content default", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))

		customStatus := http.StatusUnprocessableEntity
		customMsg := "Custom encrypted content error"
		ruleSvc := &ErrorPassthroughService{}
		ruleSvc.setLocalCache([]*model.ErrorPassthroughRule{
			{
				ID:              2,
				Name:            "override-encrypted",
				Enabled:         true,
				Priority:        1,
				ErrorCodes:      []int{http.StatusBadRequest},
				Keywords:        []string{"invalid_encrypted_content"},
				MatchMode:       model.MatchModeAny,
				Platforms:       []string{PlatformOpenAI},
				PassthroughCode: false,
				ResponseCode:    &customStatus,
				PassthroughBody: false,
				CustomMessage:   &customMsg,
			},
		})
		BindErrorPassthroughService(c, ruleSvc)

		svc := &OpenAIGatewayService{
			cfg: &config.Config{Gateway: config.GatewayConfig{ForceCodexCLI: false}},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(
					`{"error":{"message":"Encrypted content could not be decrypted","type":"invalid_request_error","code":"invalid_encrypted_content"}}`,
				)),
			}},
		}
		account := &Account{
			ID: 205, Name: "openai-pt-custom", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test"},
			Extra:       map[string]any{"openai_passthrough": true}, Status: StatusActive, Schedulable: true,
		}

		_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hi"}`))
		require.Error(t, err)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		body := rec.Body.String()
		require.Equal(t, "upstream_error", gjson.Get(body, "error.type").String())
		require.Equal(t, customMsg, gjson.Get(body, "error.message").String())
		require.False(t, gjson.Get(body, "error.code").Exists())
	})
}

// forwardOpenAIPassthroughErrorForTest 让透传账号收到给定的上游错误响应，返回写给客户端的结果。
func forwardOpenAIPassthroughErrorForTest(t *testing.T, c *gin.Context, upstreamStatus int, upstreamBody string, credentials map[string]any) {
	t.Helper()
	svc := &OpenAIGatewayService{
		cfg: &config.Config{Gateway: config.GatewayConfig{ForceCodexCLI: false}},
		httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: upstreamStatus,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		}},
	}
	account := &Account{
		ID: 301, Name: "openai-pt-hardening", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: credentials,
		Extra:       map[string]any{"openai_passthrough": true}, Status: StatusActive, Schedulable: true,
	}
	_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hi"}`))
	require.Error(t, err)
}

func newOpenAIPassthroughErrorTestContext() (*httptest.ResponseRecorder, *gin.Context) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))
	return rec, c
}

// 大小写折叠会改变字节长度的字符（Ⱥ 变长、Kelvin 符号变短、非法 UTF-8 变长）
// 曾让主机名脱敏按错位下标切片：要么越界 panic，要么把主机名原样漏给客户端。
func TestReplaceCaseInsensitive_ByteLengthChangingCaseFolding(t *testing.T) {
	const host = "h.example"
	kelvin := "\u212a"
	cases := map[string]string{
		"ascii":                      "upstream h.example rejected",
		"mixed case host":            "upstream H.Example rejected",
		"grows when lowered":         "\u023a h.example",
		"grows, host in the middle":  strings.Repeat("\u023a", 10) + " h.example tail-padding-text-xxxxxxxx",
		"shrinks when lowered":       kelvin + " h.example",
		"shrinks, repeated":          strings.Repeat(kelvin, 5) + " h.example",
		"invalid utf8":               "\xff h.example",
		"invalid utf8, host in tail": strings.Repeat("\xff", 10) + " h.example tail-padding-text-xxxxxxxx",
		"multiple occurrences":       "\u023a h.example and " + kelvin + " H.EXAMPLE again h.example",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			var out string
			require.NotPanics(t, func() { out = replaceCaseInsensitive(input, host, "[upstream]") })
			require.NotContains(t, strings.ToLower(out), host)
			require.Contains(t, out, "[upstream]")
			// 主机名以外的字节必须原样保留。
			require.Equal(t,
				strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(input, "h.example", "[upstream]"), "H.Example", "[upstream]"), "H.EXAMPLE", "[upstream]"),
				out,
			)
		})
	}

	require.Equal(t, "no match here", replaceCaseInsensitive("no match here", host, "[upstream]"))
	require.Equal(t, "", replaceCaseInsensitive("", host, "[upstream]"))
	require.Equal(t, "text", replaceCaseInsensitive("text", "", "[upstream]"))
	// 正则元字符按字面量匹配，"." 不得匹配任意字符。
	require.Equal(t, "hxexample", replaceCaseInsensitive("hxexample", host, "[upstream]"))
	// target 无法编译时宁可丢弃整段文本。
	require.Equal(t, "", replaceCaseInsensitive("text \xff here", "\xff", "[upstream]"))
}

func TestOpenAIGatewayService_APIKeyPassthrough_RuleWithoutCustomMessageSanitizesUpstreamMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	bindRule := func(c *gin.Context, customMessage *string) {
		ruleSvc := &ErrorPassthroughService{}
		ruleSvc.setLocalCache([]*model.ErrorPassthroughRule{{
			ID:              1,
			Name:            "openai-400-rule",
			Enabled:         true,
			Priority:        1,
			ErrorCodes:      []int{http.StatusBadRequest},
			MatchMode:       model.MatchModeAny,
			Platforms:       []string{PlatformOpenAI},
			PassthroughCode: true,
			PassthroughBody: false,
			CustomMessage:   customMessage,
		}})
		BindErrorPassthroughService(c, ruleSvc)
	}
	const upstreamBody = `{"error":{"message":"https://secret-upstream.example/v1?key=secret123 rejected request for sk-test-secret-key","type":"invalid_request_error","code":"invalid_value"}}`
	credentials := map[string]any{"api_key": "sk-test-secret-key", "base_url": "https://secret-upstream.example/v1"}

	t.Run("upstream message is redacted when the rule has no custom message", func(t *testing.T) {
		rec, c := newOpenAIPassthroughErrorTestContext()
		bindRule(c, nil)
		forwardOpenAIPassthroughErrorForTest(t, c, http.StatusBadRequest, upstreamBody, credentials)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		body := rec.Body.String()
		require.Equal(t, "upstream_error", gjson.Get(body, "error.type").String())
		require.False(t, gjson.Get(body, "error.code").Exists())
		require.NotContains(t, body, "secret-upstream.example")
		require.NotContains(t, body, "secret123")
		require.NotContains(t, body, "sk-test-secret-key")
		require.Contains(t, gjson.Get(body, "error.message").String(), "rejected request")
	})

	t.Run("administrator custom message is written verbatim", func(t *testing.T) {
		rec, c := newOpenAIPassthroughErrorTestContext()
		custom := "Contact support at secret-upstream.example"
		bindRule(c, &custom)
		forwardOpenAIPassthroughErrorForTest(t, c, http.StatusBadRequest, upstreamBody, credentials)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, custom, gjson.Get(rec.Body.String(), "error.message").String())
	})
}

// Codex 把 server_is_overloaded / slow_down 判为致命错误并终止会话，写进
// response.failed 前必须改写为可重试的错误码；其它上游 code 原样保留。
func TestOpenAIGatewayService_APIKeyPassthrough_CompactFailedRewritesCapacityShedCode(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for upstreamCode, wantCode := range map[string]string{
		"server_is_overloaded": openAICapacityShedRetryableClientCode,
		"slow_down":            openAICapacityShedRetryableClientCode,
		"SERVER_IS_OVERLOADED": openAICapacityShedRetryableClientCode,
		"rate_limit_exceeded":  "rate_limit_exceeded",
	} {
		t.Run(upstreamCode, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", bytes.NewReader(nil))
			MarkOpenAICompactClientStream(c)
			stop := StartOpenAICompactSSEKeepalive(c, keepaliveTestInterval)
			defer stop()
			waitForKeepaliveBeats()

			ruleSvc := &ErrorPassthroughService{}
			ruleSvc.setLocalCache([]*model.ErrorPassthroughRule{{
				ID: 1, Name: "openai-400-body", Enabled: true, Priority: 1,
				ErrorCodes: []int{http.StatusBadRequest}, MatchMode: model.MatchModeAny,
				Platforms: []string{PlatformOpenAI}, PassthroughCode: true, PassthroughBody: true,
			}})
			BindErrorPassthroughService(c, ruleSvc)

			forwardOpenAIPassthroughErrorForTest(t, c, http.StatusBadRequest,
				`{"error":{"message":"Selected model is at capacity.","type":"server_error","code":"`+upstreamCode+`"}}`,
				map[string]any{"api_key": "sk-test"})

			require.Equal(t, http.StatusOK, rec.Code)
			events := parseCompactBridgeSSE(t, stripKeepaliveComments(rec.Body.String()))
			require.Len(t, events, 1)
			require.Equal(t, "response.failed", events[0][0])
			require.Equal(t, wantCode, gjson.Get(events[0][1], "response.error.code").String())
			require.Contains(t, gjson.Get(events[0][1], "response.error.message").String(), "at capacity")
		})
	}
}
