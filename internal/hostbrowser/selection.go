package hostbrowser

import (
	"encoding/json"

	"github.com/gorilla/websocket"
)

// Query only after a user's Copy/Cut command. Do not access the browser's
// system clipboard or enable clipboard permissions for the document.
// A cut is committed only after the desktop confirms the write, and only
// if the same text is still selected in an editable control.
const selectedText = `expected => {
 let doc = document;
 while (doc.activeElement?.contentDocument) doc = doc.activeElement.contentDocument;
 const e = doc.activeElement;
 if (e?.type === "password") return "";
 const field = e?.tagName === "INPUT" || e?.tagName === "TEXTAREA";
 const text = field ? e.value.slice(e.selectionStart, e.selectionEnd) : doc.getSelection()?.toString();
 if (!text || text.length > 2097152) return "";
 if (expected && expected === text && (field || e?.isContentEditable)) doc.execCommand("delete");
 return text;
}`

func (s *session) editSelection(t *tab, msg input) {
	if msg.ID == "" || len(msg.ID) > 64 || t.execution == "" || t.Dialog != nil {
		return
	}
	args := []fields{}
	if msg.Type == "cut" {
		if t.selectionRequest != 0 || t.selectionID != msg.ID || t.selectionContext != t.execution || msg.Text == "" || len(msg.Text) > 2<<20 {
			return
		}
		args = append(args, fields{"value": msg.Text})
	}
	id := s.call(t, "Runtime.callFunction", fields{"executionContextId": t.execution, "functionDeclaration": selectedText, "returnByValue": true, "args": args})
	if msg.Type == "cut" {
		t.selectionID = ""
		s.inputPending = id
		return
	}
	t.selectionRequest, t.selectionID, t.selectionContext = id, msg.ID, t.execution
}

func (s *session) selection(t *tab, text string) {
	t.selectionRequest = 0
	if t != s.active || !s.visible || t.execution != t.selectionContext || len(text) > 2<<20 {
		t.selectionID = ""
		return
	}
	data, _ := json.Marshal(fields{"type": "selection", "id": t.selectionID, "text": text})
	s.write(websocket.TextMessage, data)
}
