package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// vostros-mcp is a lightweight stdio-to-Streamable-HTTP MCP bridge for Vostros (https://vostros.net/mcp).
// It reads newline-delimited JSON-RPC 2.0 messages from stdin, forwards them to the Vostros MCP endpoint
// with optional Bearer authentication (VOSTROS_TOKEN or ~/.config/vostros/credentials.json), and writes
// responses to stdout. Secrets are never written to stdout or stderr.
func main() {
	endpoint := flag.String("url", envOrDefault("VOSTROS_MCP_URL", "https://vostros.net/mcp"), "Vostros Streamable HTTP MCP endpoint")
	tokenFile := flag.String("token-file", "", "Optional JSON credentials file containing {\"api_token\":\"vst_...\"}")
	flag.Parse()

	token := resolveToken(*tokenFile)
	client := &http.Client{Timeout: 30 * time.Second}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	writer := bufio.NewWriter(os.Stdout)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		respBody, status, err := forward(client, *endpoint, token, line)
		if err != nil {
			emitBridgeError(writer, line, fmt.Sprintf("vostros-mcp transport error: %v", err))
			continue
		}
		if status == http.StatusAccepted || len(bytes.TrimSpace(respBody)) == 0 {
			continue
		}
		// Ensure single-line JSON-RPC output per MCP stdio framing.
		var compact bytes.Buffer
		if err := json.Compact(&compact, respBody); err == nil {
			writer.Write(compact.Bytes())
		} else {
			writer.Write(bytes.TrimSpace(respBody))
		}
		writer.WriteByte('\n')
		writer.Flush()
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "vostros-mcp stdin error: %v\n", err)
		os.Exit(1)
	}
}

func forward(client *http.Client, endpoint, token string, payload []byte) ([]byte, int, error) {
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "vostros-mcp/1.3.0")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return body, resp.StatusCode, err
}

func emitBridgeError(w *bufio.Writer, rawReq []byte, msg string) {
	var envelope struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(rawReq, &envelope)
	if len(envelope.ID) == 0 {
		// Notification failed; do not emit an unsolicited JSON-RPC response on stdout.
		fmt.Fprintf(os.Stderr, "%s\n", msg)
		return
	}
	out, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      envelope.ID,
		"error": map[string]any{
			"code":    -32000,
			"message": msg,
		},
	})
	w.Write(out)
	w.WriteByte('\n')
	w.Flush()
}

func resolveToken(explicitPath string) string {
	if tok := strings.TrimSpace(os.Getenv("VOSTROS_TOKEN")); tok != "" {
		return tok
	}
	path := explicitPath
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, ".config", "vostros", "credentials.json")
		}
	}
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var creds struct {
		APIToken    string `json:"api_token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return ""
	}
	if tok := strings.TrimSpace(creds.APIToken); tok != "" {
		return tok
	}
	return strings.TrimSpace(creds.AccessToken)
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
