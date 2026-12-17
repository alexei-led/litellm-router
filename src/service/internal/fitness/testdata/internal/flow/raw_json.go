package flow

import (
	legacy "encoding/json"
	"encoding/json/v2"
)

var (
	_ = legacy.Unmarshal
	_ = legacy.NewDecoder
	_ = json.UnmarshalRead
)
