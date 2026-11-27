package engine

// What of a backend event is kept: inline binary content becomes a short
// placeholder, and stored text is capped. The output buffer lives in daemon
// memory for as long as the agent record does, and is sent to every client.

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// maxEntryBytes caps the text of one stored OutputEntry.
	maxEntryBytes = 256 * 1024
	// outputBudgetBytes is how much entry text an agent may store at full
	// size. Past it, each further entry is cut to overBudgetEntryBytes.
	// Entries are never removed: clients page the buffer by offset.
	outputBudgetBytes    = 32 << 20
	overBudgetEntryBytes = 4 * 1024
)

// capText shortens s to at most max bytes plus a marker saying how much is
// gone. The result does not share memory with s.
func capText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return fmt.Sprintf("%s\n… [truncated: %d of %d bytes not stored]", s[:cut], len(s)-cut, len(s))
}

// contentText renders a tool result's content: a string, or a list of blocks
// as claude and pi write them. Text is kept; inline binary content (images,
// documents) becomes a placeholder; anything else is left out.
func contentText(content interface{}) string {
	switch c := content.(type) {
	case string:
		return c
	case []interface{}:
		var parts []string
		for _, item := range c {
			block, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			if text, _ := block["text"].(string); block["type"] == "text" {
				if text != "" {
					parts = append(parts, text)
				}
			} else if placeholder := binaryPlaceholder(block); placeholder != "" {
				parts = append(parts, placeholder)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// binaryPlaceholder is "[image, 412 KB]" for a block carrying base64 data,
// either as claude does ({"source":{"data":…}}) or as pi does ({"data":…}).
// It returns "" for any other block.
func binaryPlaceholder(block map[string]interface{}) string {
	data, _ := block["data"].(string)
	if source, ok := block["source"].(map[string]interface{}); ok {
		data, _ = source["data"].(string)
	}
	if data == "" {
		return ""
	}
	kind, _ := block["type"].(string)
	if kind == "" {
		kind = "binary data"
	}
	// The size of what was encoded, not of the base64.
	size := len(strings.TrimRight(data, "=")) * 3 / 4
	return fmt.Sprintf("[%s, %s]", kind, byteSize(size))
}

func byteSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%d KB", (n+512)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// hasBinaryBlock reports whether a content list carries inline binary data.
func hasBinaryBlock(content interface{}) bool {
	blocks, ok := content.([]interface{})
	if !ok {
		return false
	}
	for _, item := range blocks {
		if block, ok := item.(map[string]interface{}); ok && binaryPlaceholder(block) != "" {
			return true
		}
	}
	return false
}
