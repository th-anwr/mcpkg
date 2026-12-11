// Package drift fingerprints upstream tool metadata so changes are detectable.
package drift

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
)

// Definition includes security-relevant metadata, not just input shape.
// Supply only typed JSON from the negotiated MCP version; never custom
// marshalers. Keep the canonicalizer version pinned with the saved digest.
type Definition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Input       any    `json:"inputSchema"`
	Output      any    `json:"outputSchema"`
	Annotations any    `json:"annotations"`
}

func Fingerprint(input []Definition) (string, error) {
	if len(input) > 500 {
		return "", errors.New("drift: too many tools")
	}
	tools := append([]Definition(nil), input...)
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	for i, t := range tools {
		if t.Name == "" || (i > 0 && tools[i-1].Name == t.Name) {
			return "", errors.New("drift: empty or duplicate name")
		}
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		return "", err
	}
	if len(raw) > 1<<20 {
		return "", errors.New("drift: schema metadata too large")
	}
	sum := sha256.Sum256(raw)
	return "go-json-v1:" + hex.EncodeToString(sum[:]), nil
}
