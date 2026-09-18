package detail

// ProtocolError 详情协议/预算错误：Kind 与 Python StreamProtocolError.kind 一致，
// 由上层转 error 帧（kind 原样透传）或 HTTP 映射。
type ProtocolError struct {
	Kind string
}

func (e *ProtocolError) Error() string { return e.Kind }

func newProtocolError(kind string) error { return &ProtocolError{Kind: kind} }

// ValidationError 请求校验错误：Kind 与 Python ChartRequest ValueError 消息一致
// （契约 §2.4 的 422 列表）。
type ValidationError struct {
	Kind string
}

func (e *ValidationError) Error() string { return e.Kind }
