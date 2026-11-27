package server

type responseError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *responseError) Error() string { return e.Code + ": " + e.Message }

var (
	invalid            = &responseError{400, "invalid_request", "invalid request"}
	unsupportedVersion = &responseError{400, "unsupported_version", "unsupported envelope version"}
	unauthorized       = &responseError{401, "unauthorized", "bearer authentication required"}
	forbidden          = &responseError{403, "unauthorized", "request is outside the verified scope"}
	notFound           = &responseError{404, "not_found", "resource not found"}
	wrongMethod        = &responseError{405, "method_not_allowed", "method not allowed"}
	hashConflict       = &responseError{409, "hash_conflict", "immutable hash differs"}
	conflict           = &responseError{409, "conflict", "inconsistent replay, sequence, or transition"}
	taskCancelPending  = &responseError{409, "task_cancel_pending", "task cancelled before start"}
	requestConflict    = &responseError{409, "request_conflict", "request ID already used with different content"}
	resultConflict     = &responseError{409, "result_conflict", "a different result was already committed"}
	eventConflict      = &responseError{409, "event_conflict", "a different event was already committed"}
	sequenceGap        = &responseError{409, "sequence_gap", "an earlier event has not been committed"}
	notReady           = &responseError{409, "not_ready", "prerequisite is missing"}
	expired            = &responseError{410, "expired", "confirmation has expired"}
	tooLarge           = &responseError{413, "too_large", "byte limit exceeded"}
	unsupportedMedia   = &responseError{415, "unsupported_media_type", "unsupported media type or encoding"}
	invalidHash        = &responseError{422, "invalid_hash", "digest or byte length differs"}
	unavailable        = &responseError{503, "unavailable", "storage is unavailable"}
)

// Keep the public 403 response while distinguishing a renewable cooperative credential.
var staleCooperativeCredential = classifiedFailure{error: forbidden, reason: "credential_stale"}
