package policy

import (
	"net/http"
	clock "time"

	_ "example.invalid/thirdparty"
	wire "github.com/alexei-led/litellm-model-router/service/internal/contract"
	_ "github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	_ "github.com/alexei-led/litellm-model-router/service/internal/relay"
)

func violations() (wire.Block, string, clock.Time) {
	return wire.Block{}, http.MethodGet, clock.Now()
}
