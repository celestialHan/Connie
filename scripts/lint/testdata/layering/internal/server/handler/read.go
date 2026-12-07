package handler

type Reader interface {
	Read() string
}

func Read(reader Reader) string {
	return reader.Read()
}
