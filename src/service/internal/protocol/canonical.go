package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"slices"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func canonicalMessage(m contract.Message) ([]byte, error) {
	m.Content = slices.Clone(m.Content)
	for i := range m.Content {
		m.Content[i].SignatureSHA256 = nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	value := jsontext.Value(data)
	err = value.Canonicalize()
	return value, err
}

// Fingerprint hashes the output of an assistant message as specified in §7.4.
func Fingerprint(m Message) string {
	var ids []byte
	for _, part := range m.Parts {
		if part.Kind != KindToolUse {
			continue
		}
		if ids == nil {
			ids = append(ids, '[')
		} else {
			ids = append(ids, ',')
		}
		// View supplies valid UTF-8. AppendQuote also replaces invalid bytes
		// if the caller constructed a Message directly.
		ids, _ = jsontext.AppendQuote(ids, part.ToolUseID)
	}
	if ids != nil {
		return sha256Hex(append(ids, ']'))
	}

	var text []byte
	remaining := 512
	for _, part := range m.Parts {
		if part.Kind != KindText {
			continue
		}
		for i := range part.Text {
			if remaining == 0 {
				return sha256Hex(append(text, part.Text[:i]...))
			}
			remaining--
		}
		text = append(text, part.Text...)
	}
	return sha256Hex(text)
}

func sha256Hex(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
