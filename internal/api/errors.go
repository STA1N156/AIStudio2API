package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

type httpStatusError interface {
	HTTPStatus() int
}

type errorCodeProvider interface {
	ErrorCode() string
}

const emptyOutputMessage = aistudio.EmptyModelOutputMessage

type emptyOutputError struct{}

var ErrEmptyOutput error = emptyOutputError{}

func (emptyOutputError) Error() string     { return emptyOutputMessage }
func (emptyOutputError) HTTPStatus() int   { return http.StatusBadRequest }
func (emptyOutputError) ErrorCode() string { return "EMPTY_MODEL_OUTPUT" }

// decodeJSON 把请求正文解码为一个 JSON 值；读取或解码失败时以同一正文与读取错误逐段解码，返回其错误
func decodeJSON(r *http.Request, target any) error {
	body, readErr := io.ReadAll(r.Body)
	if readErr == nil && json.Unmarshal(body, target) == nil {
		return nil
	}
	reader := io.Reader(bytes.NewReader(body))
	if readErr != nil {
		reader = io.MultiReader(reader, errorReader{readErr})
	}
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("request body must contain one JSON value")
	}
	return nil
}

// errorReader 每次读取都返回同一个错误
type errorReader struct{ err error }

func (reader errorReader) Read([]byte) (int, error) { return 0, reader.err }

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// streamHeaders 写入并刷新流式响应头
func streamHeaders(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	return http.NewResponseController(w).Flush()
}

// writeSSE 写入具名事件并传播缓冲刷新错误
func writeSSE(w http.ResponseWriter, event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return writeSSEFrame(w, append(append(sseFrameStart(event, len(data)), data...), "\n\n"...))
}

// sseFrameStart 返回具名事件 SSE 帧到 data: 为止的开头，容量另留 size 字节正文
func sseFrameStart(event string, size int) []byte {
	frame := make([]byte, 0, len(event)+size+16)
	if event != "" {
		frame = append(append(append(frame, "event: "...), event...), '\n')
	}
	return append(frame, "data: "...)
}

// writeSSEFrame 写入完整的 SSE 帧并传播缓冲刷新错误
func writeSSEFrame(w http.ResponseWriter, frame []byte) error {
	if _, err := w.Write(frame); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

// appendJSONString 追加按 json.Marshal 转义的 JSON 字符串
func appendJSONString(buffer []byte, value string) []byte {
	encoded, _ := json.Marshal(value)
	return append(buffer, encoded...)
}

// writeSSEText 写入文本事件并刷新网络缓冲
func writeSSEText(w http.ResponseWriter, data string) error {
	if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

func statusFromError(err error) int {
	var rpcError *aistudio.RPCError
	if errors.As(err, &rpcError) && rpcError.StatusCode >= 400 && rpcError.StatusCode <= 599 {
		return rpcError.StatusCode
	}
	if errors.Is(err, context.Canceled) {
		return http.StatusServiceUnavailable
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	var notReady *aistudio.AccountsNotReadyError
	if errors.As(err, &notReady) {
		return http.StatusServiceUnavailable
	}
	if errors.Is(err, aistudio.ErrNoEligibleAccount) || errors.Is(err, aistudio.ErrInvalidArgument) {
		return http.StatusBadRequest
	}
	if errors.Is(err, aistudio.ErrModelNotFound) {
		return http.StatusNotFound
	}
	if isUnverifiedProtocolError(err) {
		return http.StatusBadRequest
	}
	var statusErr httpStatusError
	if errors.As(err, &statusErr) {
		return validHTTPStatus(statusErr.HTTPStatus())
	}
	return http.StatusBadGateway
}

// shouldWriteRequestError 判断仍在线的客户端是否需要收到结构化错误
func shouldWriteRequestError(r *http.Request, err error) bool {
	return err != nil && (!errors.Is(err, context.Canceled) || r.Context().Err() == nil)
}

func isUnverifiedProtocolError(err error) bool {
	var unverified *aistudio.UnverifiedProtocolError
	return errors.As(err, &unverified)
}

func validHTTPStatus(status int) int {
	if status >= 400 && status <= 599 {
		return status
	}
	return http.StatusBadGateway
}

func codeFromError(err error, defaultCode string) string {
	var codeErr errorCodeProvider
	if errors.As(err, &codeErr) && codeErr.ErrorCode() != "" {
		return codeErr.ErrorCode()
	}
	return defaultCode
}

// requestProtocol 返回请求路径与请求头所属的公开协议：gemini、anthropic 或 openai
func requestProtocol(r *http.Request) string {
	switch {
	case strings.HasPrefix(r.URL.Path, "/v1beta/"), strings.HasPrefix(r.URL.Path, "/upload/"), interactionsPath(r.URL.Path), geminiV1Path(r):
		return "gemini"
	case strings.HasPrefix(r.URL.Path, "/v1/messages"), r.Header.Get("Anthropic-Version") != "":
		return "anthropic"
	}
	return "openai"
}

// geminiV1Path 表示 /v1 下的 Gemini API 请求：模型方法调用、上下文缓存与长时操作，以及以 Gemini API 方式鉴权的模型与文件请求
func geminiV1Path(r *http.Request) bool {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/models/"), strings.HasPrefix(path, "/v1/cachedContents"), strings.HasPrefix(path, "/v1/operations/"):
		return true
	case path == "/v1/models", strings.HasPrefix(path, "/v1/models/"), path == "/v1/files", strings.HasPrefix(path, "/v1/files/"):
		return geminiAuth(r)
	}
	return false
}

// geminiAuth 表示请求以 Gemini API 的方式鉴权：带 x-goog-api-key 请求头或 key 查询参数，不带 Authorization
func geminiAuth(r *http.Request) bool {
	return r.Header.Get("Authorization") == "" && (r.Header.Get("X-Goog-Api-Key") != "" || r.URL.Query().Has("key"))
}

// writeAuthError 按请求所属协议写入 API key 错误，OpenAI 与 Anthropic 为 401
func writeAuthError(w http.ResponseWriter, r *http.Request) {
	switch requestProtocol(r) {
	case "gemini":
		writeGeminiAuthError(w, r)
	case "anthropic":
		writeAnthropicError(w, http.StatusUnauthorized, "authentication_error", "Invalid API Key")
	default:
		writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "Invalid API Key")
	}
}

// writeRouteNotFound 以请求所属协议的错误体返回 404，消息含请求的方法与路径
func writeRouteNotFound(w http.ResponseWriter, r *http.Request) {
	message := fmt.Sprintf("Invalid URL (%s %s)", r.Method, r.URL.Path)
	switch requestProtocol(r) {
	case "gemini":
		writeGeminiError(w, http.StatusNotFound, "NOT_FOUND", message)
	case "anthropic":
		writeAnthropicError(w, http.StatusNotFound, "not_found_error", message)
	default:
		writeOpenAIError(w, http.StatusNotFound, "not_found", message)
	}
}

// geminiInvalidKeyMessage 是 Gemini API 对无效 API key 的错误信息
const geminiInvalidKeyMessage = "API key not valid. Please pass a valid API key."

// geminiAuthFailure 是 Gemini API 认证错误的 error 对象
type geminiAuthFailure struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
	Details []any  `json:"details,omitempty"`
}

// geminiErrorInfo 是 Gemini 错误 details 中的 google.rpc.ErrorInfo
type geminiErrorInfo struct {
	Type     string            `json:"@type"`
	Reason   string            `json:"reason"`
	Domain   string            `json:"domain"`
	Metadata map[string]string `json:"metadata"`
}

// geminiLocalizedMessage 是 Gemini 错误 details 中的 google.rpc.LocalizedMessage
type geminiLocalizedMessage struct {
	Type    string `json:"@type"`
	Locale  string `json:"locale"`
	Message string `json:"message"`
}

// writeGeminiAuthError 按 Gemini API 写入 API key 错误：给出的 key 无效时为 400 INVALID_ARGUMENT 带 ErrorInfo 与 LocalizedMessage，没有 key 时为 403 PERMISSION_DENIED；Interactions 与非 SSE 的 streamGenerateContent 外层为数组
func writeGeminiAuthError(w http.ResponseWriter, r *http.Request) {
	failure := geminiAuthFailure{
		Code: http.StatusForbidden, Status: "PERMISSION_DENIED",
		Message: "Method doesn't allow unregistered callers (callers without established identity). Please use API Key or other form of API consumer identity to call this API.",
	}
	if slices.ContainsFunc(apiKeyCandidates(r), func(key string) bool { return key != "" }) {
		failure = geminiAuthFailure{Code: http.StatusBadRequest, Message: geminiInvalidKeyMessage, Status: "INVALID_ARGUMENT", Details: []any{
			geminiErrorInfo{Type: "type.googleapis.com/google.rpc.ErrorInfo", Reason: "API_KEY_INVALID", Domain: "googleapis.com", Metadata: map[string]string{"service": "generativelanguage.googleapis.com"}},
			geminiLocalizedMessage{Type: "type.googleapis.com/google.rpc.LocalizedMessage", Locale: "en-US", Message: geminiInvalidKeyMessage},
		}}
	}
	setAccessLogResponseError(w, failure.Message)
	var payload any = map[string]geminiAuthFailure{"error": failure}
	if interactionsPath(r.URL.Path) || strings.HasSuffix(r.URL.Path, ":streamGenerateContent") && r.URL.Query().Get("alt") != "sse" {
		payload = []any{payload}
	}
	writeJSON(w, failure.Code, payload)
}

// interactionsPath 判断路径是否为 v1 或 v1beta 的 Interactions 资源
func interactionsPath(path string) bool {
	for _, prefix := range []string{"/v1/interactions", "/v1beta/interactions"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// serverErrorPrefix 返回 5xx 状态对应的官方英文错误开头，其余状态返回空
func serverErrorPrefix(status int) string {
	switch {
	case status == http.StatusServiceUnavailable:
		return "Service unavailable"
	case status == http.StatusGatewayTimeout:
		return "Request timed out"
	case status == 529:
		return "Overloaded"
	case status >= 500:
		return "Internal server error"
	}
	return ""
}

// publicErrorText 只整理对外错误文案，保留内部错误供重试和诊断使用。
func publicErrorText(message string) string {
	if strings.Contains(message, "启用的账户都不具备") && strings.Contains(message, "需要") ||
		strings.Contains(message, "Google 已限制该账户使用 AI Studio") ||
		strings.Contains(message, "Google 要求先验证该账户才能继续使用 Gemini API") ||
		strings.Contains(message, "Your account must be verified before it can continue using the Gemini API.") {
		return "当前没有符合权益的账户"
	}
	if strings.Contains(message, "GetLoggingContext") || strings.Contains(message, "GetAiStudioBenefitTier") ||
		strings.Contains(message, "会话页面载入") {
		return "上游服务初始化失败，请稍后重试"
	}
	if strings.Contains(message, "WAA") || strings.Contains(message, "Camoufox") || strings.Contains(message, "SpiderMonkey") {
		return "请求准备失败，请稍后重试"
	}
	message = strings.ReplaceAll(message, "AI Studio ", "")
	return strings.TrimSpace(strings.ReplaceAll(message, "AI Studio", ""))
}

// publicErrorFields 同步清理上游错误详情，避免原文从嵌套字段漏出。
func publicErrorFields(status int, value any) any {
	switch value := value.(type) {
	case string:
		return public400Message(status, value)
	case map[string]any:
		for key, child := range value {
			value[key] = publicErrorFields(status, child)
		}
	case map[string]string:
		for key, child := range value {
			value[key] = public400Message(status, child)
		}
	case []any:
		for i, child := range value {
			value[i] = publicErrorFields(status, child)
		}
	}
	return value
}

// public400Message 统一客户可见的指定 400 提示。
func public400Message(status int, message string) string {
	if status != http.StatusBadRequest {
		return publicErrorText(message)
	}
	switch {
	case strings.Contains(message, "AI Studio 因内容策略结束生成: PROHIBITED_CONTENT"),
		strings.Contains(message, "AI Studio 因内容政策结束生成: PROHIBITED_CONTENT"):
		return aistudio.EmptyModelOutputMessage
	case strings.Contains(message, "AI Studio 拒绝当前输入: prohibited_content"):
		return "输入内容违反了Google内容政策，请切换抗截断模型以解决"
	case strings.Contains(message, "Request contains an invalid argument."):
		return "请求参数错误，请核对客户端请求参数"
	case strings.Contains(message, "Please ensure that function call turn comes immediately after a user turn or after a function response turn."):
		return "工具调用顺序错误，工具轮次需在用户轮次/另一工具轮次之后"
	case strings.Contains(message, "The input token count exceeds the maximum number of tokens allowed 1048576."):
		return "输入内容超出模型最大上下文1048576"
	case strings.Contains(message, "AI Studio 因内容策略结束生成: OTHER:") &&
		strings.Contains(message, "This request was blocked by Gemini's filters."):
		return "请求含有敏感内容，被Google安全过滤器封锁，请切换抗截断模型以解决"
	}
	return publicErrorText(message)
}

// publicErrorMessage 统一客户提示，在 5xx 错误原因前加官方英文开头。
func publicReason(err error) string {
	return publicErrorMessage(statusFromError(err), err.Error())
}

func publicErrorMessage(status int, message string) string {
	message = public400Message(status, message)
	if prefix := serverErrorPrefix(status); prefix != "" && !strings.HasPrefix(message, prefix) {
		return prefix + ": " + message
	}
	return message
}

func writeOpenAIError(w http.ResponseWriter, status int, code string, message string) {
	message = publicErrorMessage(status, message)
	setAccessLogResponseError(w, message)
	writeJSON(w, status, map[string]any{"error": openAIErrorBody{Message: message, Type: openAIErrorType(status, code), Code: code}})
}

// openAIErrorBody 是 OpenAI 错误对象，字段顺序与官方相同
type openAIErrorBody struct {
	Message string  `json:"message"`
	Type    string  `json:"type"`
	Param   *string `json:"param"`
	Code    string  `json:"code"`
}

func openAIErrorType(status int, code string) string {
	if status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound {
		return "invalid_request_error"
	}
	if code == "rate_limit_exceeded" {
		return "requests"
	}
	return "server_error"
}

func writeAnthropicError(w http.ResponseWriter, status int, errorType string, message string) {
	message = publicErrorMessage(status, message)
	setAccessLogResponseError(w, message)
	writeJSON(w, status, anthropicErrorResponse{Type: "error", Error: anthropicErrorBody{Type: errorType, Message: message}})
}

// anthropicErrorResponse 是 Anthropic 错误响应，字段顺序与官方相同
type anthropicErrorResponse struct {
	Type  string             `json:"type"`
	Error anthropicErrorBody `json:"error"`
}

// anthropicErrorBody 是 Anthropic 错误对象
type anthropicErrorBody struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func writeGeminiError(w http.ResponseWriter, status int, statusName string, message string) {
	message = public400Message(status, message)
	setAccessLogResponseError(w, message)
	writeJSON(w, status, officialOrder("gemini", map[string]any{"error": map[string]any{
		"code":    status,
		"message": message,
		"status":  statusName,
	}}))
}

// writeOpenAIRequestError 以 OpenAI 错误体写出请求失败，可重试时带 Retry-After 并在消息末尾写明重试时间
func writeOpenAIRequestError(w http.ResponseWriter, err error) {
	if writeUpstreamError(w, err) {
		return
	}
	seconds := setRetryAfter(w, err)
	writeOpenAIError(w, statusFromError(err), openAIErrorCode(err), retryMessage(err.Error(), seconds))
}

// writeOpenAISSEError 在已开始的 OpenAI 事件流中以 error 数据帧写出请求失败，可重试时在消息末尾写明重试时间
func writeOpenAISSEError(w http.ResponseWriter, err error) {
	if payload, ok := upstreamErrorPayload(err); ok {
		_ = writeSSE(w, "", payload)
		return
	}
	status := statusFromError(err)
	code := openAIErrorCode(err)
	_ = writeSSE(w, "", map[string]any{"error": openAIErrorBody{
		Message: retryMessage(publicErrorMessage(status, err.Error()), retryAfterSeconds(err)), Type: openAIErrorType(status, code), Code: code,
	}})
}

// writeAnthropicRequestError 以 Anthropic 错误体写出请求失败，可重试时带 Retry-After 并在消息末尾写明重试时间
func writeAnthropicRequestError(w http.ResponseWriter, err error) {
	if writeUpstreamError(w, err) {
		return
	}
	seconds := setRetryAfter(w, err)
	writeAnthropicError(w, statusFromError(err), anthropicErrorType(err), retryMessage(anthropicErrorMessage(err), seconds))
}

// retryMessage 在 seconds 大于 0 时于消息末尾按 OpenAI 限流消息的写法另起一句 Please try again in <seconds>s.
func retryMessage(message string, seconds int64) string {
	if seconds <= 0 {
		return message
	}
	if !strings.HasSuffix(message, ".") {
		message += "."
	}
	return message + " Please try again in " + strconv.FormatInt(seconds, 10) + "s."
}

// contextOverflow 判断错误是否为上游的上下文超限
func contextOverflow(err error) bool {
	var rpc *aistudio.RPCError
	return errors.As(err, &rpc) && rpc.ContextOverflow()
}

// anthropicErrorMessage 返回 Anthropic 错误消息，上下文超限时以 prompt is too long 开头
func anthropicErrorMessage(err error) string {
	if contextOverflow(err) {
		return "prompt is too long: " + err.Error()
	}
	return err.Error()
}

// writeGeminiRequestError 以 Gemini 错误体写出请求失败，可重试时带 Retry-After 与 RetryInfo
func writeGeminiRequestError(w http.ResponseWriter, err error) {
	if writeUpstreamError(w, err) {
		return
	}
	payload := geminiErrorPayload(err, setRetryAfter(w, err))
	setAccessLogResponseError(w, err.Error())
	writeJSON(w, statusFromError(err), officialOrder("gemini", map[string]any{"error": payload}))
}

// geminiErrorPayload 返回 Gemini 错误对象，seconds 大于 0 时 details 带该时长的 RetryInfo
func geminiErrorPayload(err error, seconds int64) map[string]any {
	status := statusFromError(err)
	payload := map[string]any{"code": status, "message": public400Message(status, err.Error()), "status": geminiErrorStatus(err)}
	if seconds > 0 {
		payload["details"] = []any{map[string]any{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": strconv.FormatInt(seconds, 10) + "s"}}
	}
	return payload
}

func upstreamErrorPayload(err error) (map[string]any, bool) {
	var empty emptyOutputError
	if errors.As(err, &empty) {
		return map[string]any{"error": map[string]any{"code": 400, "message": empty.Error(), "status": "EMPTY_MODEL_OUTPUT"}}, true
	}
	var rpc *aistudio.RPCError
	if !errors.As(err, &rpc) {
		return nil, false
	}
	message := rpc.Message
	if rpc.StatusCode == 400 && strings.Contains(message, "The input token count exceeds the maximum number of tokens allowed 131072.") {
		message = "预设或其他内容被谷歌拦截，并试图路由至降智模型，已帮您拦截降智路由，请自行排查预设或其他内容"
	}
	var payload map[string]any
	for _, raw := range []json.RawMessage{rpc.ResponseBody, json.RawMessage(rpc.Message)} {
		if json.Unmarshal(raw, &payload) == nil && payload["error"] != nil {
			if detail, ok := payload["error"].(map[string]any); ok {
				text, _ := detail["message"].(string)
				if message != rpc.Message {
					text = message
				}
				if text != "" {
					detail["message"] = public400Message(rpc.StatusCode, text)
				}
			}
			publicErrorFields(rpc.StatusCode, payload)
			return payload, true
		}
	}
	detail := map[string]any{"code": statusFromError(err), "message": public400Message(rpc.StatusCode, message), "status": geminiErrorStatus(err)}
	if len(rpc.Metadata) > 0 {
		detail["details"] = []any{map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": maps.Clone(rpc.Metadata)}}
	}
	publicErrorFields(rpc.StatusCode, detail)
	return map[string]any{"error": detail}, true
}

func writeUpstreamError(w http.ResponseWriter, err error) bool {
	payload, ok := upstreamErrorPayload(err)
	if !ok {
		return false
	}
	setRetryAfter(w, err)
	if detail, ok := payload["error"].(map[string]any); ok {
		if message, ok := detail["message"].(string); ok {
			setAccessLogResponseError(w, message)
		}
	}
	writeJSON(w, statusFromError(err), payload)
	return true
}

// setRetryAfter 在错误给出可重试时刻时写入 Retry-After 秒数并返回它，否则返回 0
func setRetryAfter(w http.ResponseWriter, err error) int64 {
	seconds := retryAfterSeconds(err)
	if seconds > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
	}
	return seconds
}

// retryAfterSeconds 返回错误给出的可重试时刻距现在的秒数，没有可重试时刻时返回 0
func retryAfterSeconds(err error) int64 {
	var retry interface{ RetryAt(time.Time) time.Time }
	if !errors.As(err, &retry) {
		return 0
	}
	now := time.Now()
	at := retry.RetryAt(now)
	if !at.After(now) {
		return 0
	}
	return int64(math.Ceil(at.Sub(now).Seconds()))
}

func writeAdminError(w http.ResponseWriter, status int, code string, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{
		"code":    code,
		"message": publicErrorText(message),
	}})
}

func openAIErrorCode(err error) string {
	if errors.Is(err, context.Canceled) {
		return "request_canceled"
	}
	if errors.Is(err, aistudio.ErrModelNotFound) {
		return "model_not_found"
	}
	var notReady *aistudio.AccountsNotReadyError
	if errors.As(err, &notReady) {
		return "account_unavailable"
	}
	if errors.Is(err, aistudio.ErrNoEligibleAccount) {
		return "account_required"
	}
	var feedback *aistudio.PromptFeedbackError
	if errors.As(err, &feedback) {
		return "invalid_prompt"
	}
	if errors.Is(err, aistudio.ErrInvalidArgument) || isUnverifiedProtocolError(err) {
		return "invalid_request"
	}
	if contextOverflow(err) {
		return "context_length_exceeded"
	}
	switch statusFromError(err) {
	case http.StatusNotFound:
		return codeFromError(err, "model_not_found")
	case http.StatusTooManyRequests:
		return "rate_limit_exceeded"
	default:
		return codeFromError(err, "upstream_error")
	}
}

func anthropicErrorType(err error) string {
	if isUnverifiedProtocolError(err) {
		return "invalid_request_error"
	}
	return anthropicStatusErrorType(statusFromError(err))
}

// anthropicStatusErrorType 返回 HTTP 状态对应的 Anthropic 错误类型
func anthropicStatusErrorType(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusGatewayTimeout:
		return "timeout_error"
	case 529:
		return "overloaded_error"
	default:
		return "api_error"
	}
}

func geminiErrorStatus(err error) string {
	switch statusFromError(err) {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusConflict:
		return "ALREADY_EXISTS"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		return "INTERNAL"
	}
}
