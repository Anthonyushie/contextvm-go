package core

import (
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// EncodeContent turns a JSON-RPC message into the content of a KindMessage event.
func EncodeContent(msg jsonrpc.Message) (string, error) {
	if msg == nil {
		return "", errors.New("encoding message: message is nil")
	}
	data, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return "", fmt.Errorf("encoding message: %w", err)
	}
	return string(data), nil
}

// DecodeContent reads the JSON-RPC message in the content of a KindMessage event.
func DecodeContent(content string) (jsonrpc.Message, error) {
	msg, err := jsonrpc.DecodeMessage([]byte(content))
	if err != nil {
		return nil, fmt.Errorf("decoding message: %w", err)
	}
	return msg, nil
}

// IsRequest reports whether msg is a request that expects a response.
func IsRequest(msg jsonrpc.Message) bool {
	req, ok := msg.(*jsonrpc.Request)
	return ok && req.ID.IsValid()
}

// IsNotification reports whether msg is a request without an id.
func IsNotification(msg jsonrpc.Message) bool {
	req, ok := msg.(*jsonrpc.Request)
	return ok && !req.ID.IsValid()
}

// IsResponse reports whether msg is a result or an error response.
func IsResponse(msg jsonrpc.Message) bool {
	_, ok := msg.(*jsonrpc.Response)
	return ok
}

// RequestID returns the id of a request, or the id of the request that a
// response answers. For a notification, IsValid on the returned id is false.
//
// An id can be used as a map key: it only ever holds nil, an int64 or a string.
// The number 1 and the string "1" are different keys.
func RequestID(msg jsonrpc.Message) jsonrpc.ID {
	switch m := msg.(type) {
	case *jsonrpc.Request:
		return m.ID
	case *jsonrpc.Response:
		return m.ID
	default:
		return jsonrpc.ID{}
	}
}

// Method returns the method of a request or notification, and "" for a response.
func Method(msg jsonrpc.Message) string {
	if req, ok := msg.(*jsonrpc.Request); ok {
		return req.Method
	}
	return ""
}
