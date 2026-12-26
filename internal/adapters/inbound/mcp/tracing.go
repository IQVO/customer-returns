package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

// tracerName is the OTel instrumentation scope of the MCP tool spans.
const tracerName = "github.com/IQVO/customer-returns/internal/adapters/inbound/mcp"

// spanToolName bounds the client-chosen tool name to the registered tools, so
// it can never invent span names.
func spanToolName(name string) string {
	switch name {
	case "get_return_authorization", "list_return_authorizations":
		return name
	default:
		return "unknown"
	}
}

// traceToolCalls opens one span per tools/call, including the calls the SDK
// refuses before a handler runs. A failed call marks the span with a fixed
// text: tool error texts repeat client input.
func traceToolCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		name := spanToolName(call.Params.Name)
		ctx, span := otel.Tracer(tracerName).Start(ctx, "mcp.tool "+name)
		defer span.End()
		span.SetAttributes(attribute.String("mcp.tool.name", name))

		res, err := next(ctx, method, req)
		if out, isCall := res.(*mcp.CallToolResult); err != nil || (isCall && out != nil && out.IsError) {
			span.SetStatus(codes.Error, "tool call failed")
		}
		return res, err
	}
}
