package service

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// openAIUpstreamClientErrorFallbackType 是上游没给 error.type 时的兜底值。
// 与 handleCompatErrorResponse 对 400 的取值保持一致。
const openAIUpstreamClientErrorFallbackType = "invalid_request_error"

// openAIUpstreamClientErrorFallbackMessage 是上游连 message 都没给时的兜底文案。
// 仍然比 "Upstream request failed" 明确：它说明拒绝来自请求本身，而不是链路故障。
const openAIUpstreamClientErrorFallbackMessage = "Upstream rejected the request"

// isOpenAIDeterministicClientError 判断上游状态码是否表示「请求本身非法」。
//
// 只认 400：同一份请求体换任何账号、重试多少次都会得到同样的结果。
//   - 401/402/403 是网关运营方的凭据/账单问题，继续包成 502，不向客户端暴露上游账号状态。
//   - 404/405 既可能是模型不存在，也可能是上游 base_url 配错，同属运营方问题，保持现状。
//   - 429 已有独立分支映射成 429。
//   - 413 在更上面就按 request-body-too-large 走 failover 了。
func isOpenAIDeterministicClientError(statusCode int) bool {
	return statusCode == http.StatusBadRequest
}

// writeOpenAIUpstreamClientError 以 OpenAI 错误体形状回写确定性客户端错误。
//
// 保留上游的 type/code/param：客户端靠 param 定位是哪个字段非法（上游会给出形如
// input[8].tools[1].tools[2].parameters 的路径），靠 code 判断是否值得重试。归一成
// {type:"upstream_error", message:"Upstream request failed"} 会把这些信息全部抹掉。
//
// upstreamMsg 由调用方传入，调用方已做过 sanitizeUpstreamErrorMessage 与
// redactAgentIdentitySensitiveBody；这里不重复清洗，也不回落读取原始 body 的
// message，避免绕开那两道脱敏。
// writeOpenAIContextLengthExceededError writes the OpenAI Responses shape for a
// prompt that does not fit the model's context window, so clients can tell it
// apart from other rejected requests (for example to compact and resend).
func writeOpenAIContextLengthExceededError(c *gin.Context, statusCode int, message string) {
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    "invalid_request_error",
			"code":    "context_length_exceeded",
			"message": openAIContextWindowClientMessage,
		},
	})
}

func writeOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, upstreamMsg string) {
	errorPayload := gin.H{"type": openAIUpstreamClientErrorFallbackType}
	if errType := upstreamClientErrorToken(gjson.GetBytes(body, "error.type").String()); errType != "" {
		errorPayload["type"] = errType
	}
	if code := upstreamClientErrorToken(extractUpstreamErrorCode(body)); code != "" {
		errorPayload["code"] = code
	}
	message := upstreamClientErrorMessage(statusCode)
	if isOpenAIContextWindowError(upstreamMsg, body) {
		message, errorPayload["code"] = openAIContextWindowClientMessage, "context_length_exceeded"
	}
	errorPayload["message"] = message

	c.JSON(statusCode, gin.H{"error": errorPayload})
}

// WriteOpenAIUpstreamClientError preserves a structured deterministic upstream
// client error when the handler has exhausted all eligible accounts.
func WriteOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, upstreamMsg string) {
	writeOpenAIUpstreamClientError(c, statusCode, body, upstreamMsg)
}

const openAIContextWindowClientMessage = "Input exceeds the context window of this model"

var upstreamClientErrorTokenPattern = regexp.MustCompile(`^[a-z]+(_[a-z0-9]+)*$`)

func upstreamClientErrorToken(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 64 && upstreamClientErrorTokenPattern.MatchString(value) {
		return value
	}
	return ""
}

func upstreamClientErrorMessage(statusCode int) string {
	switch {
	case statusCode == http.StatusBadRequest:
		return openAIUpstreamClientErrorFallbackMessage
	case statusCode == http.StatusUnauthorized:
		return "Upstream authentication failed, please contact administrator"
	case statusCode == http.StatusForbidden:
		return "Upstream access forbidden, please contact administrator"
	case statusCode == http.StatusTooManyRequests:
		return "Upstream rate limit exceeded, please retry later"
	case statusCode >= 500:
		return "Upstream service temporarily unavailable"
	}
	return "Upstream request failed"
}

func sanitizeOpenAIUpstreamErrorFrameForClient(payload []byte) ([]byte, bool) {
	if !gjson.ValidBytes(payload) {
		return payload, false
	}
	if hit, _, _ := detectOpenAICyberPolicy(payload); hit {
		return payload, false
	}
	message := extractOpenAISSEErrorMessage(payload)
	code := ""
	if isOpenAIContextWindowError(message, payload) {
		message, code = openAIContextWindowClientMessage, "context_length_exceeded"
	} else {
		message = upstreamClientErrorMessage(openAIStreamFailedEventSemanticStatus(payload, message+" "+gjson.GetBytes(payload, "code").String()))
	}
	for _, path := range []string{"response.error", "error"} {
		value := gjson.GetBytes(payload, path)
		if value.Type != gjson.String && !value.IsObject() {
			continue
		}
		var replacement any = message
		if value.IsObject() {
			obj := map[string]any{"message": message}
			if errType := upstreamClientErrorToken(value.Get("type").String()); errType != "" {
				obj["type"] = errType
			}
			if code == "" {
				code = upstreamClientErrorToken(value.Get("code").String())
			}
			if code != "" {
				obj["code"] = code
			}
			for _, key := range []string{"status_code", "status"} {
				if status := value.Get(key); status.Type == gjson.Number {
					obj[key] = status.Int()
				}
			}
			replacement = obj
		}
		updated, err := sjson.SetBytes(payload, path, replacement)
		if err != nil {
			return payload, false
		}
		return updated, !bytes.Equal(updated, payload)
	}
	if !gjson.GetBytes(payload, "message").Exists() {
		return payload, false
	}
	if code == "" {
		code = upstreamClientErrorToken(gjson.GetBytes(payload, "code").String())
	}
	var codeValue any
	if code != "" {
		codeValue = code
	}
	updated, err := sjson.SetBytes(payload, "message", message)
	if err == nil {
		updated, err = sjson.SetBytes(updated, "code", codeValue)
	}
	if err == nil && gjson.GetBytes(updated, "param").Exists() {
		updated, err = sjson.SetBytes(updated, "param", nil)
	}
	if err != nil {
		return payload, false
	}
	return updated, !bytes.Equal(updated, payload)
}

func sanitizeOpenAIErrorEventForClient(payload []byte) []byte {
	if !bytes.Contains(payload, []byte(`"error`)) {
		return payload
	}
	switch gjson.GetBytes(payload, "type").String() {
	case "error", "response.failed":
		if sanitized, ok := sanitizeOpenAIUpstreamErrorFrameForClient(payload); ok {
			return sanitized
		}
	}
	return payload
}

func openAIUpstreamErrorClientMessage(payload []byte, fallback string) string {
	if hit, _, _ := detectOpenAICyberPolicy(payload); hit {
		return fallback
	}
	if sanitized, ok := sanitizeOpenAIUpstreamErrorFrameForClient(payload); ok {
		if message := extractOpenAISSEErrorMessage(sanitized); message != "" {
			return message
		}
	}
	return upstreamClientErrorMessage(http.StatusBadGateway)
}

func (s *OpenAIGatewayService) sanitizeOpenAIStreamErrorFrameForClient(c *gin.Context, payload []byte, eventType string, clientOutputStarted bool) ([]byte, bool) {
	sanitized, changed := sanitizeOpenAIResponseFailedEventForClient(payload, eventType, clientOutputStarted)
	if changed && c != nil {
		if message := extractOpenAISSEErrorMessage(payload); message != "" {
			detail := ""
			if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
				detail = truncateString(string(payload), 2048)
			}
			setOpsUpstreamError(c, openAIStreamFailureStatus(payload, message), message, detail)
		}
	}
	return sanitized, changed
}
