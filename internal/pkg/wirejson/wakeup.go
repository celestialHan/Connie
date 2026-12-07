package wirejson

const (
	WakeupVersionHeader = "X-Connie-Wakeup-Version"
	WakeupVersion       = "1"
	WorkAvailable       = `{"type":"work_available"}`
)

// IsWorkAvailable accepts only the version 1 work-available object.
func IsWorkAvailable(payload []byte) bool {
	value, err := Decode(payload)
	if err != nil {
		return false
	}
	return Shape(value, map[string]Rule{"type": Enum("work_available")}, nil)
}
