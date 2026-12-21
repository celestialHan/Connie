package serverapi

import "encoding/json"

// Decode the scrubbed Server response after credential handling. Keep the
// transport's generic JSON objects out of the Agent service contract.
func DecodeResponse[T any](data map[string]any, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, ErrInvalidInput
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
