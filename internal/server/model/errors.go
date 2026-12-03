package model

type ResponseError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *ResponseError) Error() string { return e.Code + ": " + e.Message }

var (
	InvalidDisplayName = &ResponseError{400, "invalid_display_name", "invalid session display name"}
	Invalid            = &ResponseError{400, "invalid_request", "invalid request"}
	UnsupportedVersion = &ResponseError{400, "unsupported_version", "unsupported envelope version"}
	Unauthorized       = &ResponseError{401, "unauthorized", "bearer authentication required"}
	Forbidden          = &ResponseError{403, "unauthorized", "request is outside the verified scope"}
	NotFound           = &ResponseError{404, "not_found", "resource not found"}
	WrongMethod        = &ResponseError{405, "method_not_allowed", "method not allowed"}
	HashConflict       = &ResponseError{409, "hash_conflict", "immutable hash differs"}
	Conflict           = &ResponseError{409, "conflict", "inconsistent replay, sequence, or transition"}
	TaskCancelPending  = &ResponseError{409, "task_cancel_pending", "task cancelled before start"}
	RequestConflict    = &ResponseError{409, "request_conflict", "request ID already used with different content"}
	ResultConflict     = &ResponseError{409, "result_conflict", "a different result was already committed"}
	EventConflict      = &ResponseError{409, "event_conflict", "a different event was already committed"}
	SequenceGap        = &ResponseError{409, "sequence_gap", "an earlier event has not been committed"}
	NotReady           = &ResponseError{409, "not_ready", "prerequisite is missing"}
	Expired            = &ResponseError{410, "expired", "confirmation has expired"}
	TooLarge           = &ResponseError{413, "too_large", "byte limit exceeded"}
	UnsupportedMedia   = &ResponseError{415, "unsupported_media_type", "unsupported media type or encoding"}
	InvalidHash        = &ResponseError{422, "invalid_hash", "digest or byte length differs"}
	Unavailable        = &ResponseError{503, "unavailable", "storage is unavailable"}
)

// Classified failures retain the existing wire error and carry a fixed log reason.
type ClassifiedFailure struct {
	Err    error
	Reason string
}

func (f ClassifiedFailure) Unwrap() error { return f.Err }

func (f ClassifiedFailure) Error() string { return f.Err.Error() }
