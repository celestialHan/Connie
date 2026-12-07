package service

type reader struct{}

func NewReader() reader { return reader{} }

func (reader) Read() string { return "injected" }
