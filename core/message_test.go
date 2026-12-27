package core

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

func makeID(t *testing.T, value any) jsonrpc.ID {
	t.Helper()
	id, err := jsonrpc.MakeID(value)
	if err != nil {
		t.Fatalf("MakeID(%v): %v", value, err)
	}
	return id
}

func TestContentRoundTrip(t *testing.T) {
	tests := []struct {
		name           string
		msg            jsonrpc.Message
		content        string
		isRequest      bool
		isNotification bool
		isResponse     bool
		id             jsonrpc.ID
		method         string
	}{
		{
			name:      "request with a number id",
			msg:       &jsonrpc.Request{ID: makeID(t, float64(1)), Method: "tools/call", Params: json.RawMessage(`{"name":"a<b>&c"}`)},
			content:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a<b>&c"}}`,
			isRequest: true,
			id:        makeID(t, float64(1)),
			method:    "tools/call",
		},
		{
			name:      "request with a string id",
			msg:       &jsonrpc.Request{ID: makeID(t, "abc"), Method: MethodInitialize},
			content:   `{"jsonrpc":"2.0","id":"abc","method":"initialize"}`,
			isRequest: true,
			id:        makeID(t, "abc"),
			method:    "initialize",
		},
		{
			name:       "result response",
			msg:        &jsonrpc.Response{ID: makeID(t, float64(0)), Result: json.RawMessage(`{"tools":[]}`)},
			content:    `{"jsonrpc":"2.0","id":0,"result":{"tools":[]}}`,
			isResponse: true,
			id:         makeID(t, float64(0)),
		},
		{
			name:       "error response",
			msg:        &jsonrpc.Response{ID: makeID(t, float64(2)), Error: &jsonrpc.Error{Code: CodeServerError, Message: "Unauthorized"}},
			content:    `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"Unauthorized"}}`,
			isResponse: true,
			id:         makeID(t, float64(2)),
		},
		{
			name:           "notification",
			msg:            &jsonrpc.Request{Method: MethodInitialized},
			content:        `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			isNotification: true,
			method:         "notifications/initialized",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content, err := EncodeContent(tt.msg)
			if err != nil {
				t.Fatalf("EncodeContent: %v", err)
			}
			if content != tt.content {
				t.Errorf("EncodeContent() = %s, want %s", content, tt.content)
			}

			msg, err := DecodeContent(content)
			if err != nil {
				t.Fatalf("DecodeContent: %v", err)
			}
			if !reflect.DeepEqual(msg, tt.msg) {
				t.Errorf("DecodeContent() = %+v, want %+v", msg, tt.msg)
			}

			if got := IsRequest(msg); got != tt.isRequest {
				t.Errorf("IsRequest() = %v, want %v", got, tt.isRequest)
			}
			if got := IsNotification(msg); got != tt.isNotification {
				t.Errorf("IsNotification() = %v, want %v", got, tt.isNotification)
			}
			if got := IsResponse(msg); got != tt.isResponse {
				t.Errorf("IsResponse() = %v, want %v", got, tt.isResponse)
			}
			if got := RequestID(msg); got != tt.id {
				t.Errorf("RequestID() = %v, want %v", got.Raw(), tt.id.Raw())
			}
			if got := Method(msg); got != tt.method {
				t.Errorf("Method() = %q, want %q", got, tt.method)
			}
		})
	}
}

func TestDecodeContentErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "empty", content: ""},
		{name: "not JSON", content: "hello"},
		{name: "wrong version", content: `{"jsonrpc":"1.0","id":1,"method":"ping"}`},
		{name: "no method and no id", content: `{"jsonrpc":"2.0","result":{}}`},
		{name: "id is an object", content: `{"jsonrpc":"2.0","id":{},"method":"ping"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if msg, err := DecodeContent(tt.content); err == nil {
				t.Errorf("DecodeContent(%q) = %+v, want an error", tt.content, msg)
			}
		})
	}
}

func TestNilMessage(t *testing.T) {
	if _, err := EncodeContent(nil); err == nil {
		t.Error("EncodeContent(nil) succeeded, want an error")
	}
	if IsRequest(nil) || IsNotification(nil) || IsResponse(nil) {
		t.Error("a nil message was classified as a request, notification or response")
	}
	if RequestID(nil).IsValid() || Method(nil) != "" {
		t.Error("a nil message has an id or a method")
	}
}

// Later steps keep pending requests in a map from request id to event id.
func TestRequestIDAsMapKey(t *testing.T) {
	pending := map[jsonrpc.ID]string{}
	for _, request := range []struct{ content, eventID string }{
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}`, "number"},
		{`{"jsonrpc":"2.0","id":"1","method":"ping"}`, "string"},
		{`{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`, "large"},
	} {
		msg, err := DecodeContent(request.content)
		if err != nil {
			t.Fatalf("DecodeContent(%s): %v", request.content, err)
		}
		pending[RequestID(msg)] = request.eventID
	}

	tests := []struct {
		name     string
		response string
		want     string
	}{
		{name: "number", response: `{"jsonrpc":"2.0","id":1,"result":{}}`, want: "number"},
		{name: "string", response: `{"jsonrpc":"2.0","id":"1","result":{}}`, want: "string"},
		{name: "above 2^53", response: `{"jsonrpc":"2.0","id":9007199254740993,"result":{}}`, want: "large"},
		{name: "one below", response: `{"jsonrpc":"2.0","id":9007199254740992,"result":{}}`, want: ""},
		{name: "unknown", response: `{"jsonrpc":"2.0","id":2,"result":{}}`, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, err := DecodeContent(tt.response)
			if err != nil {
				t.Fatalf("DecodeContent: %v", err)
			}
			if got := pending[RequestID(msg)]; got != tt.want {
				t.Errorf("pending[%v] = %q, want %q", RequestID(msg).Raw(), got, tt.want)
			}
		})
	}
}
