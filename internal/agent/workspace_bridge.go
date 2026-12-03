package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/version"
)

// The bridge lets a coding agent in a workspace use the gateway's models and
// the workspace's tools without holding the gateway key: it listens on the
// loopback, takes any key, and adds the real one. A key copied out of the
// workspace would work anywhere; the bridge works only inside it.
//
//	/v1/...       the gateway's OpenAI-compatible API, as pi and Cline call it
//	/mcp          an MCP server with the platform tools
//	/mcp/{alias}  one of the gateway's MCP servers, passed through
//
// Each gateway server is a server of its own to the coding agent, so its
// owner can turn one off there.

func (r *runner) serveBridge(ctx context.Context) {
	if err := serve(ctx, strings.TrimPrefix(bridgeURL, "http://"), r.bridge()); err != nil {
		r.log.Warn("workspace: the coding agent has no models, since the bridge could not listen", "error", err)
	}
}

func (r *runner) bridge() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v1/", r.modelProxy())
	mux.HandleFunc("POST /mcp", r.serveMCP)
	// Streamable HTTP's other methods: no server-sent stream and no session
	// to end, which clients accept.
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("DELETE /mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/mcp/{alias}", r.mcpProxy)
	return mux
}

// modelProxy passes /v1/... to the gateway's API with the workspace's key.
// Answers stream through as they come. A 401 means the key was replaced, so
// the bootstrap is fetched again for the next request.
func (r *runner) modelProxy() http.Handler {
	return r.gatewayProxy(func(pr *httputil.ProxyRequest) {
		base, err := url.Parse(r.snapshot().Gateway.BaseURL)
		if err != nil {
			return
		}
		r.toGateway(pr, base, strings.TrimPrefix(pr.In.URL.Path, "/v1"))
	})
}

// mcpProxy passes a request to the gateway's MCP server the path names,
// with the workspace's key. Its session, event streams and all pass
// through as they are.
func (r *runner) mcpProxy(w http.ResponseWriter, req *http.Request) {
	alias, servers := req.PathValue("alias"), r.snapshot().Gateway.MCP
	i := slices.IndexFunc(servers, func(s protocol.MCPServer) bool { return s.Alias == alias })
	if i < 0 {
		http.Error(w, "this workspace has no MCP server "+alias, http.StatusNotFound)
		return
	}
	base, err := url.Parse(servers[i].URL)
	if err != nil {
		http.Error(w, "the MCP server's address is not valid", http.StatusBadGateway)
		return
	}
	r.gatewayProxy(func(pr *httputil.ProxyRequest) {
		r.toGateway(pr, base, "")
	}).ServeHTTP(w, req)
}

// gatewayProxy passes requests on to the gateway as rewrite says, streaming
// answers as they come.
func (r *runner) gatewayProxy(rewrite func(*httputil.ProxyRequest)) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite:        rewrite,
		Transport:      r.gw.http.Transport,
		FlushInterval:  -1,
		ModifyResponse: r.refreshOn401,
	}
}

// toGateway sends a request on to the gateway with the workspace's key in
// place of whatever key the coding agent sent.
func (r *runner) toGateway(pr *httputil.ProxyRequest, base *url.URL, path string) {
	forward(pr, base, path, r.apiKey())
	pr.Out.Header.Del("X-Api-Key")
	// The gateway's Sessions screen shows the workspace as one session.
	pr.Out.Header.Set(protocol.SessionHeader, r.cfg.AgentID)
}

// refreshOn401 fetches the bootstrap again when the gateway refused the
// key, which means it was replaced, so the next request has the new one.
func (r *runner) refreshOn401(resp *http.Response) error {
	if resp.StatusCode == http.StatusUnauthorized {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = r.refresh(ctx)
		}()
	}
	return nil
}

// serveMCP answers one JSON-RPC message. Its tools are the platform tools,
// which the control plane runs.
func (r *runner) serveMCP(w http.ResponseWriter, req *http.Request) {
	var msg rpcMessage
	if err := json.NewDecoder(io.LimitReader(req.Body, maxMCPBody)).Decode(&msg); err != nil {
		writeRPC(w, rpcMessage{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "not JSON"}})
		return
	}
	// A notification has no id and wants no answer.
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	out := rpcMessage{JSONRPC: "2.0", ID: msg.ID}
	result, err := r.mcpMethod(req.Context(), msg)
	if err != nil {
		re, ok := errors.AsType[*rpcError](err)
		if !ok {
			re = &rpcError{Code: -32603, Message: err.Error()}
		}
		out.Error = re
	} else {
		out.Result, _ = json.Marshal(result)
	}
	writeRPC(w, out)
}

func writeRPC(w http.ResponseWriter, msg rpcMessage) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(msg)
}

func (r *runner) mcpMethod(ctx context.Context, msg rpcMessage) (any, error) {
	switch msg.Method {
	case "initialize":
		return map[string]any{
			// The version the runtime's own client speaks.
			"protocolVersion": mcpProtocol,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "keera", "version": version.String()},
			"instructions": "Tools of this Keera workspace: its connectors, such as repositories and " +
				"folders. They act for the workspace's owner.",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": r.mcpTools()}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		raw, _ := json.Marshal(msg.Params)
		if err := json.Unmarshal(raw, &p); err != nil || p.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "tools/call needs a name"}
		}
		text, images, isError := r.bridgeTools().call(ctx, p.Name, string(p.Arguments))
		return map[string]any{"content": mcpContent(text, images, r.snapshot().Agent.TextOnly), "isError": isError}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "no method " + msg.Method}
	}
}

// bridgeTools are the workspace's platform tools.
func (r *runner) bridgeTools() *toolbox {
	b := newToolbox(r.log)
	r.addPlatformTools(b, r.snapshot(), protocol.WorkspaceToolPath)
	return b
}

func (r *runner) mcpTools() []mcpTool {
	defs := r.bridgeTools().defs()
	out := make([]mcpTool, 0, len(defs))
	for _, d := range defs {
		out = append(out, mcpTool{
			Name: d.Function.Name, Description: d.Function.Description, InputSchema: d.Function.Parameters,
		})
	}
	return out
}

// mcpContent is a tool's result as MCP content: its text, then its images,
// which a coding agent shows its model. A model that reads only text is
// told they were left out.
func mcpContent(text string, images []string, textOnly bool) []map[string]string {
	if len(images) > 0 && textOnly {
		text = strings.TrimSpace(text + "\n" + imagesNote(len(images), true))
		images = nil
	}
	content := []map[string]string{{"type": "text", "text": text}}
	for _, url := range images {
		mime, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,")
		if ok {
			content = append(content, map[string]string{"type": "image", "mimeType": mime, "data": data})
		}
	}
	return content
}
