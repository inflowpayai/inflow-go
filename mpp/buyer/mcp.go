package buyer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	mcpclient "github.com/tempoxyz/mpp-go/pkg/mcp/client"
	foundation "github.com/tempoxyz/mpp-go/pkg/mpp"
)

func paymentReply(result mcp.Result, err error) (map[string]any, error) {
	var wire *jsonrpc.Error
	var raw []byte
	if errors.As(err, &wire) && wire.Code == foundation.MCPPaymentRequiredCode {
		raw = wire.Data
	} else if tool, ok := result.(*mcp.CallToolResult); err == nil && ok && tool != nil {
		value, present := tool.Meta[foundation.MCPPaymentRequiredMetaKey]
		if !present {
			return nil, err
		}
		raw, _ = json.Marshal(value)
		err = &jsonrpc.Error{Code: foundation.MCPPaymentRequiredCode, Message: "payment required in tool result metadata", Data: raw}
	} else {
		return nil, err
	}
	var reply map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&reply) != nil {
		return nil, err
	}
	return reply, err
}

// MCPMiddleware installs automatic payment handling for one MCP client. Install
// once instead of mcpclient.Wrap. A tool invocation can create one credential
// and resend it once for the identical, unexpired challenge. On uncertain
// delivery, use errors.As to recover the submitted credential from
// [mcpclient.ReconciliationError] before initiating another purchase.
func MCPMiddleware(config mcpclient.Config) mcp.Middleware {
	purchase := mcpclient.Middleware(config)
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			var terminal *mcpclient.ReconciliationError
			var offered any
			handler := purchase(func(ctx context.Context, method string, r mcp.Request) (mcp.Result, error) {
				p, ok := r.GetParams().(*mcp.CallToolParams)
				if method != "tools/call" || !ok || p == nil {
					return next(ctx, method, r)
				}
				value, paid := p.Meta[foundation.MCPCredentialMetaKey]
				if !paid {
					result, err := next(ctx, method, r)
					reply, _ := paymentReply(result, err)
					offered = reply["challenges"]
					return result, err
				}
				// Upstream validates attached credentials before calling this handler.
				raw, _ := json.Marshal(value)
				var credential foundation.Credential
				decoded := json.Unmarshal(raw, &credential) == nil
				for attempt := 0; ; attempt++ {
					result, err := next(ctx, method, r)
					reply, cause := paymentReply(result, err)
					if cause == nil {
						return result, nil
					}
					if attempt == 0 && decoded && ctx.Err() == nil && repeatOffer(reply, offered, credential) {
						continue
					}
					// Keep a JSON-RPC cause away from the upstream payment-selection loop.
					terminal = &mcpclient.ReconciliationError{Credential: &credential, Cause: cause}
					return nil, mcpclient.ErrPaymentReconciliationRequired
				}
			})
			result, err := handler(ctx, method, req)
			if terminal != nil {
				return nil, terminal
			}
			return result, err
		}
	}
}

func repeatOffer(reply map[string]any, offered any, credential foundation.Credential) bool {
	if kind := credential.Payload["type"]; kind == "hash" || kind == "zone" || credential.Payload["hash"] != nil {
		return false
	}
	if expires := credential.Challenge.Expires; expires != "" {
		deadline, err := time.Parse(time.RFC3339Nano, expires)
		if err != nil || !time.Now().Before(deadline) {
			return false
		}
	}
	for key, val := range reply {
		if key != "challenges" && !(key == "httpStatus" && val == json.Number("402")) {
			return false
		}
	}
	repeated, ok := reply["challenges"].([]any)
	if !ok || len(repeated) != 1 {
		return false
	}
	original, _ := offered.([]any)
	// Credential echoes omit the description. Require a unique original offer
	// for this echo before comparing the entire repeated challenge.
	var selected any
	for _, offer := range original {
		raw, _ := json.Marshal(offer)
		var c foundation.Challenge
		if json.Unmarshal(raw, &c) != nil || !reflect.DeepEqual(c.ToEcho(), credential.Challenge) {
			continue
		}
		if selected != nil {
			return false
		}
		selected = offer
	}
	return selected != nil && reflect.DeepEqual(selected, repeated[0])
}
