package hostbrowser

import "encoding/json"

// Deliberately decode only the notifications the workspace needs. Do not
// forward the browser control protocol, network headers or cookies to the UI.
type event struct {
	ID                int
	Method, SessionID string
	Error             json.RawMessage
	Result            struct {
		Success bool
		Result  struct{ Value string }
	}
	Params struct {
		Element                                                               struct{ ObjectID string }
		UUID, SuggestedFileName, Error                                        string
		Canceled                                                              bool
		Data                                                                  []byte
		SessionID, FrameID, ParentFrameID, NavigationID, URL, Name, ErrorText string
		DialogID, Type, Message, DefaultValue                                 string
		ExecutionContextID                                                    string
		AuxData                                                               struct{ FrameID, Name string }
	}
}
