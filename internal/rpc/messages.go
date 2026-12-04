package rpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"novapanel/internal/agent"
	"novapanel/internal/audit"
	"novapanel/internal/jobs"
	"novapanel/internal/rpcerr"
	"slices"
	"sync"
	"time"
)

type Role uint8

const (
	ReadOnly Role = iota
	Admin
	Owner
)

type CodedError = rpcerr.CodedError

var Errf = rpcerr.Errf

type Verb struct {
	Name                 string
	Public               bool
	MinRole              Role
	ReadOnly             bool
	Scope                string
	Slow, Effectful, MFA bool
	SealedInput          bool
	Module               string
	Internal             bool
	MaxDeadlineMs        int
	NewArgs              func() any
	// Durable jobs may carry trusted fields that public admission must reject.
	NewJobArgs   func() any
	JobObjectKey func(any) string
	ObjectKey    func(any) string
	// ResolveObjectKey is read-only and runs only after registry authorization.
	ResolveObjectKey func(context.Context, *agent.Agent, any) (string, error)
	Run              func(context.Context, *agent.Agent, any) (any, error)
	Exec             func(context.Context, *agent.Agent, *jobs.Job) error
	ValidateRecovery func(context.Context, *agent.Agent, *jobs.Job) error
	Recover          func(context.Context, *agent.Agent, *jobs.Job) error
}

var Registry = map[string]Verb{}

func Register(v Verb) {
	if v.Name == "" || v.NewArgs == nil || v.Run == nil {
		panic("incomplete verb registration")
	}
	if v.Slow != (v.Exec != nil) || (v.Effectful && !v.Slow) || (v.SealedInput && !v.Slow) {
		panic("inconsistent slow/effectful handler registration")
	}
	if _, ok := Registry[v.Name]; ok {
		panic("duplicate verb: " + v.Name)
	}
	Registry[v.Name] = v
}

type AuditEvent struct {
	Principal                                   audit.Principal
	Actor, Role, Verb, ObjectKey, Outcome, Code string
	Detail                                      map[string]any
}
type AuditSink interface{ Record(AuditEvent) }
type AuditFunc func(AuditEvent)

func (f AuditFunc) Record(e AuditEvent) { f(e) }

type authRate struct {
	updated int64
	tokens  float64
}
type Server struct {
	authMu            sync.Mutex
	authRates         map[uint32]authRate
	Agent             *agent.Agent
	WebUID            uint32
	Registry          map[string]Verb
	Sessions          SessionResolver
	Audit             AuditSink
	DurableAudit      func(AuditEvent) error
	DefaultDeadlineMs int
}

func NewServer(a *agent.Agent) *Server {
	s := &Server{Agent: a, WebUID: ^uint32(0), Registry: Registry, Sessions: closedSessions{}, Audit: AuditFunc(func(AuditEvent) {}), DefaultDeadlineMs: 120000}
	if a.Store != nil {
		s.Sessions = storedSessions{a: a}
	}
	if a.Audit != nil {
		s.DurableAudit = func(e AuditEvent) error {
			return a.Audit.Record(audit.Event{Principal: e.Principal, Actor: e.Actor, Role: e.Role, Verb: e.Verb, ObjectKey: e.ObjectKey, Outcome: e.Outcome, Code: e.Code, Detail: e.Detail})
		}
	}
	return s
}
func (s *Server) Dispatch(ctx context.Context, req Request) (reply Reply) {
	caller := CallerFrom(ctx)
	event := AuditEvent{Principal: callerPrincipal(caller), Actor: req.Actor, Role: caller.Role, Verb: req.Verb, Detail: map[string]any{"stage": "authz"}}
	mutation := false
	var releaseMutation func()
	defer func() {
		if releaseMutation != nil {
			releaseMutation()
		}
	}()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("rpc: dispatch panic: %v", r)
			reply = Err("agent_error", "Internal agent error")
		}
		reply.ID = req.ID
		event.Code = reply.Code
		event.Outcome = "ok"
		if !reply.OK {
			event.Outcome = "refused"
			if reply.Code == "agent_error" {
				event.Outcome = "error"
			}
		}
		if s.DurableAudit != nil {
			if err := s.DurableAudit(event); err != nil {
				// Never log reply data, claim tokens, or sink errors here.
				log.Print("rpc: completion audit unavailable")
				// These successful replies follow committed, unrecoverable secret effects.
				preserve := reply.OK && (req.Verb == "job.claim" || req.Verb == "mfa.confirm" || req.Verb == "tokens.create")
				if mutation && !preserve {
					reply = Err("agent_error", "Durable audit unavailable")
					reply.ID = req.ID
				}
			}
		}
		if s.Audit != nil {
			s.Audit.Record(event)
		}
	}()
	v, ok := s.Registry[req.Verb]
	if !ok {
		return Err("unknown_verb", "Unknown verb")
	}
	if v.Internal && (caller.Peer != s.WebUID || caller.Peer == 0) {
		return Err("forbidden", "Forbidden")
	}
	mutation = !v.ReadOnly
	// Disabled modules and slow verbs without a configured queue stay closed.
	if v.Module != "" || (v.Effectful && !v.Slow) || (v.Slow && s.Agent.Jobs == nil) {
		return Err("unsupported", "Unavailable in this phase")
	}
	event.ObjectKey = requestObjectKey(req)
	if caller.Role == "" && caller.Kind == "" && req.Session != "" {
		resolver := s.Sessions
		if resolver == nil {
			resolver = closedSessions{}
		}
		var resolved Caller
		var err error
		if stored, ok := resolver.(storedSessions); ok && req.Verb == "session.start" {
			resolved, err = stored.resolve(ctx, req.Session, false)
		} else {
			resolved, err = resolver.Resolve(ctx, req.Session)
		}
		if err != nil {
			if req.Verb != "session.start" {
				return Err("unauthenticated", "Authentication required")
			}
			resolved = Caller{}
		}
		resolved.Peer = caller.Peer
		caller = resolved
	}
	event.Principal = callerPrincipal(caller)
	event.Role = caller.Role
	if !object(req.Args) {
		return Err("bad_request", "Object args required")
	}
	if req.Verb == "session.start" && (caller.Kind == "user" || caller.Kind == "token" || caller.Role != "") {
		return Err("precondition_failed", "Anonymous session required")
	}
	if caller.Kind == "anon" && req.Verb != "session.start" && req.Verb != "session.login" {
		return Err("unauthenticated", "Authentication required")
	}
	selfService := false
	switch req.Verb {
	case "session.reauth", "session.logout", "mfa.enroll", "mfa.confirm", "mfa.disable":
		if caller.Kind != "user" || caller.UserID == "" || caller.Session == "" {
			return Err("forbidden", "User session required")
		}
		selfService = true
	}
	ownJob := false
	if (req.Verb == "job.status" || req.Verb == "job.claim") && s.Agent.Store != nil && callerIdentity(caller) != "" {
		var target struct {
			ID    string `json:"id"`
			JobID string `json:"job_id"`
		}
		if json.Unmarshal(req.Args, &target) == nil {
			id := target.ID
			if req.Verb == "job.claim" {
				id = target.JobID
			}
			j, err := s.Agent.Store.GetJob(ctx, id)
			ownJob = err == nil && j.CreatedBy == callerIdentity(caller)
		}
	}
	if ownJob {
		// Ownership bypasses only the job status/claim role and scope gate.
	} else if caller.Kind == "token" || caller.Role == "token" {
		if v.Internal || v.Scope == "" || (!slices.Contains(caller.Scopes, v.Scope) && !slices.Contains(caller.Scopes, "*")) {
			return Err("forbidden", "Forbidden")
		}
	} else if !v.Public && !(v.Internal && v.Name == "tokens.verify" && req.Session == "") {
		if caller.Role == "" {
			return Err("unauthenticated", "Authentication required")
		}
		rank, known := map[string]Role{"read_only": ReadOnly, "admin": Admin, "owner": Owner}[caller.Role]
		if !known || (rank == ReadOnly && !v.ReadOnly && !selfService) || (rank < v.MinRole && !(rank == ReadOnly && v.ReadOnly)) {
			return Err("forbidden", "Forbidden")
		}
	}
	reauthWindow := s.Agent.Cfg.ReauthWindowSec
	if reauthWindow <= 0 {
		reauthWindow = 300
	}
	now := s.Agent.Now()
	if v.MFA && !((caller.Kind == "token" || caller.Role == "token") && caller.Automation) && (caller.Kind == "token" || caller.Role == "token" || (caller.Kind != "user" && callerIdentity(caller) != "local-root") || caller.MFAat <= 0 || caller.MFAat > now || now-caller.MFAat > int64(reauthWindow)*1000) {
		r := Err("forbidden", "Reauthentication required")
		r.Data = map[string]bool{"reauth_required": true}
		return r
	}
	if !(req.Verb == "session.start" && caller.Kind == "anon") && !s.allowAuthentication(caller.Peer, req.Verb, req.Args) {
		return Err("rate_limited", "Authentication rate limit exceeded")
	}
	caller.Actor = req.Actor
	if caller.Actor == "" && caller.Role == "owner" && caller.Peer == 0 {
		caller.Actor = "root@local"
	}
	ctx = WithCaller(ctx, caller)
	ctx = context.WithValue(ctx, presentedSessionKey{}, req.Session)
	// Job authority is an admission snapshot, not a dependency on a live session.
	role, scopes := caller.Role, []string(nil)
	authorized := v.MFA
	if caller.Kind == "token" || caller.Role == "token" {
		role, scopes = "token", caller.Scopes
		authorized = caller.Automation
	}
	ctx = jobs.WithMetadata(ctx, jobs.Metadata{CreatedBy: callerIdentity(caller), Actor: caller.Actor, Role: role, Scopes: scopes, Automation: authorized, Effectful: v.Effectful})
	if v.Slow && req.IdempotencyKey != "" {
		if len(req.IdempotencyKey) > 256 {
			return Err("bad_request", "Invalid idempotency key")
		}
		h := sha256.Sum256(append(append([]byte(req.Verb), 0), req.Args...))
		ctx = jobs.WithIdempotency(ctx, req.IdempotencyKey, hex.EncodeToString(h[:]))
	}
	max := v.MaxDeadlineMs
	if max <= 0 {
		max = s.DefaultDeadlineMs
	}
	if max <= 0 {
		max = 120000
	}
	ms := req.DeadlineMs
	if ms <= 0 || ms > max {
		ms = max
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
	defer cancel()
	if v.Slow && req.IdempotencyKey != "" {
		unlock, err := s.Agent.Jobs.LockIdempotency(ctx)
		if err != nil {
			return errorReply(err)
		}
		defer unlock()
		result, found, err := s.Agent.Jobs.Replay(ctx)
		if err != nil {
			return errorReply(err)
		}
		if found {
			event.Detail["stage"] = "enqueue"
			return OK(result)
		}
	}
	args := v.NewArgs()
	d := json.NewDecoder(bytes.NewReader(req.Args))
	d.DisallowUnknownFields()
	if err := d.Decode(args); err != nil {
		return Err("bad_request", "Invalid arguments")
	}
	if validator, ok := args.(interface{ Validate() error }); ok {
		if err := validator.Validate(); err != nil {
			return errorReply(err)
		}
	}
	if v.ObjectKey != nil && v.ResolveObjectKey == nil {
		if key := v.ObjectKey(args); key != "site:" {
			event.ObjectKey = key
		}
	}
	if v.ResolveObjectKey != nil {
		event.Detail["stage"] = "resolve"
		key, err := v.ResolveObjectKey(ctx, s.Agent, args)
		if err != nil {
			return errorReply(err)
		}
		event.ObjectKey = key
		event.Detail["stage"] = "authz"
	}
	if mutation && s.Agent.Jobs != nil {
		var err error
		ctx, releaseMutation, err = s.Agent.Jobs.AdmitMutation(ctx)
		if err != nil {
			return errorReply(err)
		}
	}
	if mutation && s.DurableAudit != nil {
		pre := event
		pre.Outcome = "ok"
		if err := s.DurableAudit(pre); err != nil {
			return Err("agent_error", "Durable audit unavailable")
		}
	}
	if mutation {
		if err := s.Agent.CheckMutationAdmission(); err != nil {
			return errorReply(err)
		}
	}
	if mutation && s.Agent.Store != nil {
		pending, err := s.Agent.Store.TLSIntent(ctx)
		if err != nil {
			return errorReply(err)
		}
		if len(pending) > 0 {
			return Err("precondition_failed", "Unresolved TLS publication")
		}
	}
	event.Detail["stage"] = "exec"
	data, err := v.Run(ctx, s.Agent, args)
	if ctx.Err() != nil {
		return Err("deadline_exceeded", "Deadline exceeded")
	}
	if err != nil {
		return errorReply(err)
	}
	if req.Verb == "job.claim" {
		event.Detail["stage"] = "claim"
	}
	return OK(data)
}
func errorReply(err error) Reply {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return Err("deadline_exceeded", "Deadline exceeded")
	}
	if errors.Is(err, jobs.ErrRecoveryBlocked) {
		return Err("precondition_failed", "Startup recovery unresolved")
	}
	var ce *CodedError
	if errors.As(err, &ce) && validCode(ce.Code) {
		r := Err(ce.Code, ce.Msg)
		var reauth *reauthError
		if errors.As(err, &reauth) {
			r.Data = map[string]bool{"reauth_required": true}
		}
		return r
	}
	log.Printf("rpc: handler error: %v", err)
	return Err("agent_error", "Internal agent error")
}
func validCode(code string) bool {
	switch code {
	case "unknown_verb", "bad_request", "invalid_argument", "unauthenticated", "forbidden", "not_found", "conflict", "precondition_failed", "locked", "deadline_exceeded", "agent_error", "interrupted", "unsupported", "rate_limited":
		return true
	}
	return false
}
