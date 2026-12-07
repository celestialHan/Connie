package handler

import "connie/internal/server/dal"

func Observe() string { return dal.Read() }
