package flow

import (
	seals "github.com/alexei-led/litellm-model-router/service/internal/receipt"
	logrecords "github.com/alexei-led/litellm-model-router/service/internal/records"
)

var (
	_ *logrecords.Writer
	_ = seals.New
)
