package ai

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
)

// Conversation kinds (AI_CONVERSATIONS.md 3.2).
const (
	ConvJob  = "job"
	ConvSync = "sync"
	ConvCall = "call"
	// ConvTranslation groups the calls of one knowledge translation run (KNOWLEDGE_TRANSLATION.md).
	ConvTranslation = "translation"
)

// ConvRef names the work a call belongs to: a case_create job, a knowledge sync, or a call of its own.
type ConvRef struct {
	Kind      string
	Ref       string
	ProductID int
	Title     string
}

// Exchange is one call as the conversation store receives it. Reply is empty when Err is set.
type Exchange struct {
	// CallID identifies this LLM call; the request-reply rows of the call carry the same ID.
	CallID   string
	Ref      ConvRef
	Feature  string
	Provider string
	Model    string
	Sent     []models.Message
	Reply    string
	// ReplyKind labels the stored reply ("" = "reply"; ChatOpts.ReplyKind).
	ReplyKind string
	Err       error
}

// ConversationStore keeps every exchange. It must not change the call: errors are logged only.
type ConversationStore interface {
	SaveExchange(ctx context.Context, ex Exchange) error
}

// RequestUpdate is one request-reply status change of an LLM call, as the store receives it.
type RequestUpdate struct {
	CallID   string
	Ref      ConvRef
	Feature  string
	Provider string
	RequestStatus
}

// RequestStore keeps the request-reply status of every ai-manager request (optional: a
// ConversationStore that also implements it gets the updates). Errors are logged only.
type RequestStore interface {
	SaveRequest(ctx context.Context, u RequestUpdate) error
}

// requestStoreTimeout bounds one status write; it runs inside the poll loop.
const requestStoreTimeout = 2 * time.Second

// storeTimeout bounds how long a call waits for its exchange to be stored.
const storeTimeout = 5 * time.Second

func newCallRef(feature string) ConvRef {
	var b [2]byte
	_, _ = rand.Read(b[:])
	title := feature
	if title == "" {
		title = "unknown"
	}
	return ConvRef{Kind: ConvCall, Ref: fmt.Sprintf("call-%d-%s", time.Now().UnixNano(), hex.EncodeToString(b[:])), Title: title}
}

// convRefOf returns the conversation the call belongs to: the caller's, or a new one of its own.
func convRefOf(opts ChatOpts) ConvRef {
	if opts.Conversation != nil && opts.Conversation.Kind != "" && opts.Conversation.Ref != "" {
		return *opts.Conversation
	}
	return newCallRef(opts.Feature)
}

// requestObserver returns the onRequest callback that writes status changes to rs.
// A store error or panic is logged and never reaches the call.
func requestObserver(ctx context.Context, rs RequestStore, callID string, opts ChatOpts) func(string, RequestStatus) {
	ref := *opts.Conversation
	return func(provider string, st RequestStatus) {
		defer func() {
			if p := recover(); p != nil {
				log.Printf("ai requests: %s: store panicked: %v", st.RequestID, p)
			}
		}()
		// Detached from the caller: the "abandoned" update must land even after a cancel.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestStoreTimeout)
		defer cancel()
		u := RequestUpdate{CallID: callID, Ref: ref, Feature: opts.Feature, Provider: provider, RequestStatus: st}
		if err := rs.SaveRequest(sctx, u); err != nil {
			log.Printf("ai requests: %s %s: %v", st.RequestID, st.Status, err)
		}
	}
}

// saveExchange hands the call to the store. A store error or panic is logged and never reaches
// the caller; the store gets its own deadline, detached from the caller's cancellation.
func saveExchange(ctx context.Context, cs ConversationStore, callID string, sent []models.Message, opts ChatOpts, res ChatResult, callErr error) {
	ref := convRefOf(opts)
	ex := Exchange{CallID: callID, Ref: ref, Feature: opts.Feature, Provider: res.Provider, Model: res.Model,
		Sent: append([]models.Message(nil), sent...), Err: callErr}
	if callErr == nil {
		ex.Reply = res.Text
		if opts.ReplyKind != nil {
			ex.ReplyKind = opts.ReplyKind(res.Text)
		}
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("ai conversations: %s/%s: store panicked: %v", ref.Kind, ref.Ref, p)
		}
	}()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := cs.SaveExchange(sctx, ex); err != nil {
		log.Printf("ai conversations: %s/%s: %v", ref.Kind, ref.Ref, err)
	}
}
