package api

// KNOWLEDGE_AUTHORING.md: the AI story composer and a story's description, flow and extra case links.
//
//	POST /api/products/{id}/knowledge/stories/compose          {lang, epic_code, text, feature_codes} -> proposal (nothing saved)
//	POST /api/products/{id}/knowledge/stories/compose/submit   {epic_code, text, feature_codes, description, flow_mermaid, links, new_cases} -> 201 story
//	PUT  /api/products/{id}/knowledge/stories/{code}/details   {lang, description, flow_mermaid, links} -> story

import (
	"errors"
	"log"
	"net/http"

	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/knowledge"
)

// handleStoryAuthoring serves the routes above; it reports whether rest was one of them.
func (r *Router) handleStoryAuthoring(w http.ResponseWriter, req *http.Request, pid int, rest []string, canWrite bool) bool {
	compose := len(rest) == 2 && rest[1] == "compose"
	submit := len(rest) == 3 && rest[1] == "compose" && rest[2] == "submit"
	details := len(rest) == 3 && rest[2] == "details" && rest[1] != "compose"
	if len(rest) == 0 || rest[0] != "stories" || !(compose || submit || details) {
		return false
	}
	want := http.MethodPost
	if details {
		want = http.MethodPut
	}
	if req.Method != want {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return true
	}
	if !canWrite {
		writeJSONError(w, http.StatusForbidden, "your role cannot change the knowledge base")
		return true
	}
	ctx := req.Context()
	switch {
	case compose:
		var body knowledge.ComposeRequest
		if !decodeStrictJSON(w, req, 1<<17, &body) {
			return true
		}
		out, err := r.kb.ComposeStory(ctx, pid, body)
		if err != nil {
			writeComposeError(w, err)
			return true
		}
		writeJSON(w, http.StatusOK, out)
	case submit:
		var body knowledge.ComposeSubmit
		if !decodeStrictJSON(w, req, 1<<20, &body) {
			return true
		}
		out, err := r.kb.SubmitComposedStory(ctx, pid, userID(req), body)
		if err != nil {
			writeKnowledgeError(w, err)
			return true
		}
		writeJSON(w, http.StatusCreated, out)
	case details:
		var body knowledge.StoryDetailsBody
		if !decodeStrictJSON(w, req, 1<<18, &body) {
			return true
		}
		out, err := r.kb.UpdateStoryDetails(ctx, pid, rest[1], userID(req), body)
		respond(w, out, err)
	}
	return true
}

func writeComposeError(w http.ResponseWriter, err error) {
	var ce *knowledge.ComposeError
	switch {
	case errors.Is(err, ai.ErrDisabled):
		writeAIDisabled(w)
	case errors.Is(err, knowledge.ErrComposeDisabled):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
	case errors.As(err, &ce):
		log.Printf("knowledge: %v", err)
		switch {
		case ce.Timeout:
			writeJSONError(w, http.StatusGatewayTimeout, "the AI did not answer in time; nothing was saved. Try again, or describe a smaller story")
		case ce.BadReply:
			writeJSONError(w, http.StatusBadGateway, "the AI answered twice in a form that cannot be used; nothing was saved. Try again, or reword the description")
		default:
			writeJSONError(w, http.StatusBadGateway, "the AI service could not be reached or refused the request; nothing was saved. Try again in a moment, or write the story by hand")
		}
	default:
		writeKnowledgeError(w, err)
	}
}
