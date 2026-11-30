package jobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"novapanel/internal/audit"
	"novapanel/internal/id"
	"novapanel/internal/rpcerr"
	"novapanel/internal/secret"
	"novapanel/internal/store"
	"sync"
	"time"
)

type Sealer interface {
	Seal([]byte) (secret.Sealed, error)
	Open(secret.Sealed) ([]byte, error)
}
type Auditor interface {
	Record(audit.Event) error
	Healthy() error
}
type realClock struct{}

func (realClock) Now() int64 { return time.Now().UnixMilli() }

type Queue struct {
	publicationErr  error  // sticky publication storage/audit failure
	configCustody   string // trusted startup dependency, immutable while running
	admission       func() error
	startupReady    bool
	startupGate     chan struct{}
	store           Persistence
	sealer          Sealer
	audit           Auditor
	clock           Clock
	operationMu     operationGuard
	operationsReady bool
	recoveryBlocked bool
	startupBlocked  bool
	mu              sync.Mutex
	runner          func(context.Context, *Job) error
	running         bool
	startup         func(context.Context) (*Job, error)
	resume          func(context.Context, *Job) error
	attemptDeadline func(string) time.Duration
	postRecovery    func(context.Context) error
	wake            chan struct{}
	locks           keyedLock
}

func NewQueue(s Persistence, sealer Sealer, log Auditor) *Queue {
	return &Queue{store: s, sealer: sealer, audit: log, clock: realClock{}, wake: make(chan struct{}, 1), startupGate: make(chan struct{}, 1)}
}
func (q *Queue) SetClock(c Clock) { q.clock = c }
func (q *Queue) SetRunner(run func(context.Context, *Job) error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.runner = run
}
func (q *Queue) SetAttemptDeadline(deadline func(string) time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.attemptDeadline = deadline
}
func (q *Queue) record(j Job, outcome, code, stage string) error {
	if q.audit == nil {
		return errors.New("jobs: audit not configured")
	}
	if e := q.audit.Healthy(); e != nil {
		return e
	}
	detail := map[string]any{"job_id": j.ID, "stage": stage}
	if stage == "exec" && j.Verb == "site.update" {
		if st, ok := q.store.(interface {
			OperationChildren(context.Context, string) ([]store.OperationChild, error)
		}); ok {
			children, err := st.OperationChildren(context.Background(), j.ID)
			if err != nil {
				return err
			}
			if len(children) > 0 {
				var aggregate []map[string]any
				for _, child := range children {
					aggregate = append(aggregate, map[string]any{"ordinal": child.Ordinal, "child_kind": child.Kind, "status": child.Status, "typed_error": child.TypedError})
				}
				detail["children"] = aggregate
			}
		}
	}
	return q.audit.Record(audit.Event{Principal: audit.JobPrincipal(j.CreatedBy, j.Role, j.Scopes), Actor: j.Actor, Role: j.Role, Verb: j.Verb, ObjectKey: j.ObjectKey, Outcome: outcome, Code: code, Detail: detail})
}
func (q *Queue) Enqueue(ctx context.Context, verb string, args any, objectKey string) (EnqueueResult, error) {
	return q.enqueue(ctx, verb, args, objectKey, false, nil)
}

// EnqueueSiteCreate reserves site metadata and the idempotency record with its job.
func (q *Queue) EnqueueSiteCreate(ctx context.Context, args any, objectKey string, reserve func(context.Context, *sql.Tx, *store.Job) error) (EnqueueResult, error) {
	return q.enqueue(ctx, "site.create", args, objectKey, false, nil, reserve)
}

// EnqueueCronCreate commits the cron reservation with its job.
func (q *Queue) EnqueueCronCreate(ctx context.Context, args any, objectKey string, reserve func(context.Context, *sql.Tx, *store.Job) error) (EnqueueResult, error) {
	return q.enqueue(ctx, "cron.create", args, objectKey, false, nil, reserve)
}

type databaseIntent struct {
	password string
	database *store.Database
	user     *store.DatabaseUser
}

// Secondary locks are acquired after the parent database job lock.
func (q *Queue) LockDatabaseName(ctx context.Context, name string) (func(), error) {
	return q.lockSecondary(ctx, "dbname:"+name)
}

func (q *Queue) LockDatabaseUser(ctx context.Context, username string) (func(), error) {
	return q.lockSecondary(ctx, "dbuser:"+username)
}

func (q *Queue) EnqueueDatabase(ctx context.Context, verb string, args any, objectKey, password string, database *store.Database, user *store.DatabaseUser) (EnqueueResult, error) {
	return q.enqueue(ctx, verb, args, objectKey, false, &databaseIntent{password, database, user})
}

type idempotencyKey struct{}
type idempotencyRequest struct{ key, hash string }

// WithIdempotency is called by trusted RPC dispatch after authentication.
func WithIdempotency(ctx context.Context, key, hash string) context.Context {
	return context.WithValue(ctx, idempotencyKey{}, idempotencyRequest{key, hash})
}

// LockIdempotency serializes dispatch through admission, including handler preconditions.
func (q *Queue) LockIdempotency(ctx context.Context) (func(), error) {
	m, ok := MetadataFrom(ctx)
	r, _ := ctx.Value(idempotencyKey{}).(idempotencyRequest)
	if !ok || m.CreatedBy == "" || r.key == "" {
		return nil, rpcerr.Errf("forbidden", "trusted job identity required")
	}
	return q.locks.lockContext(ctx, "idempotency:"+claimHash(m.CreatedBy+"\x00"+r.key))
}

func (q *Queue) Replay(ctx context.Context) (EnqueueResult, bool, error) {
	m, ok := MetadataFrom(ctx)
	r, _ := ctx.Value(idempotencyKey{}).(idempotencyRequest)
	if !ok || m.CreatedBy == "" || r.key == "" {
		return EnqueueResult{}, false, rpcerr.Errf("forbidden", "trusted job identity required")
	}
	if err := q.healthy(); err != nil {
		return EnqueueResult{}, false, err
	}
	p, ok := q.store.(interface {
		ReplayJob(context.Context, string, string, string) (store.Job, []byte, bool, error)
	})
	if !ok || q.sealer == nil {
		return EnqueueResult{}, false, errors.New("jobs: idempotency unavailable")
	}
	j, saved, found, err := p.ReplayJob(ctx, m.CreatedBy, claimHash(m.CreatedBy+"\x00"+r.key), r.hash)
	if errors.Is(err, store.ErrIdempotencyConflict) {
		return EnqueueResult{}, false, rpcerr.Errf("conflict", "Idempotency key reused")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return EnqueueResult{}, false, rpcerr.Errf("not_found", "Claim unavailable")
	}
	if err != nil || !found {
		return EnqueueResult{}, found, err
	}
	result, err := q.replayResult(j, saved)
	return result, true, err
}

func (q *Queue) replayResult(j Job, saved []byte) (EnqueueResult, error) {
	if len(saved) == 0 {
		return EnqueueResult{Job: j, ClaimState: "none"}, nil
	}
	var sealed secret.Sealed
	if json.Unmarshal(saved, &sealed) != nil || q.sealer == nil {
		return EnqueueResult{}, errors.New("jobs: invalid saved claim")
	}
	plain, err := q.sealer.Open(sealed)
	if err != nil {
		return EnqueueResult{}, errors.New("jobs: saved claim unavailable")
	}
	defer clear(plain)
	var binding struct{ JobID, Owner, Token string }
	if json.Unmarshal(plain, &binding) != nil || binding.JobID != j.ID || binding.Owner != j.CreatedBy || binding.Token == "" {
		return EnqueueResult{}, errors.New("jobs: saved claim binding mismatch")
	}
	return EnqueueResult{Job: j, ClaimToken: binding.Token, ClaimState: "live"}, nil
}

func (q *Queue) enqueue(ctx context.Context, verb string, args any, objectKey string, sealed bool, intent *databaseIntent, reserve ...func(context.Context, *sql.Tx, *store.Job) error) (EnqueueResult, error) {
	var result EnqueueResult
	// Fail fast while agent startup is closed; recheck under the lease below
	// so a concurrent close cannot admit work after this initial check.
	if q.admission != nil {
		if err := q.admission(); err != nil {
			return result, err
		}
	}
	ctx, release, err := q.AdmitMutation(ctx)
	if err != nil {
		return result, err
	}
	defer release()
	if q.admission != nil {
		if err := q.admission(); err != nil {
			return result, err
		}
	}
	m, ok := MetadataFrom(ctx)
	if !ok || m.CreatedBy == "" {
		return result, rpcerr.Errf("forbidden", "trusted job identity required")
	}
	if verb == "" {
		return result, rpcerr.Errf("invalid_argument", "verb required")
	}
	raw, e := json.Marshal(args)
	if e != nil {
		if sealed {
			return result, errors.New("jobs: input encoding failed")
		}
		return result, e
	}
	jid, e := id.New()
	if e != nil {
		return result, e
	}
	if sealed {
		defer clear(raw)
		raw, e = q.sealInput(jid, verb, objectKey, raw)
		if e != nil {
			return result, e
		}
	}
	var token [32]byte
	if _, e = rand.Read(token[:]); e != nil {
		return result, e
	}
	text := base64.RawURLEncoding.EncodeToString(token[:])
	now := q.clock.Now()
	j := Job{ID: jid, Verb: verb, Args: raw, ObjectKey: objectKey, Actor: m.Actor, Role: m.Role, CreatedBy: m.CreatedBy, Scopes: m.Scopes, Automation: m.Automation, Effectful: m.Effectful, State: "queued", Created: now, Updated: now}
	if e = q.healthy(); e != nil {
		return result, e
	}
	claim := store.JobClaim{JobID: j.ID, ClaimHash: claimHash(text), Expires: 0}
	var nonce, ciphertext []byte
	if intent != nil {
		if q.sealer == nil || intent.password == "" {
			return result, errors.New("jobs: database intent unavailable")
		}
		payload, err := json.Marshal(inputPayload{j.ID, j.Verb, j.ObjectKey, json.RawMessage(raw)})
		if err != nil {
			return result, errors.New("jobs: input encoding failed")
		}
		// Bind the secret to the exact public intent as well as its job identity.
		secretPayload, err := json.Marshal(struct {
			Binding  json.RawMessage `json:"binding"`
			Password string          `json:"password"`
		}{payload, intent.password})
		clear(payload)
		if err != nil {
			return result, errors.New("jobs: input encoding failed")
		}
		sealedSecret, err := q.sealer.Seal(secretPayload)
		clear(secretPayload)
		if err != nil {
			return result, errors.New("jobs: input sealing failed")
		}
		nonce, ciphertext = sealedSecret.Nonce, sealedSecret.Ciphertext
	}
	request, _ := ctx.Value(idempotencyKey{}).(idempotencyRequest)
	p, ok := q.store.(interface {
		AdmitJob(context.Context, store.Job, store.JobClaim, string, string, []byte, []byte, []byte, ...func(context.Context, *sql.Tx, *store.Job) error) (store.Job, []byte, bool, error)
	})
	if !ok {
		return result, errors.New("jobs: atomic admission unavailable")
	}
	var sealedToken []byte
	key := ""
	if request.key != "" {
		if q.sealer == nil || request.hash == "" {
			return result, errors.New("jobs: idempotency unavailable")
		}
		key = claimHash(m.CreatedBy + "\x00" + request.key)
		binding, err := json.Marshal(struct{ JobID, Owner, Token string }{j.ID, m.CreatedBy, text})
		if err != nil {
			return result, err
		}
		s, err := q.sealer.Seal(binding)
		clear(binding)
		if err != nil {
			return result, errors.New("jobs: claim sealing failed")
		}
		sealedToken, e = json.Marshal(s)
		if e != nil {
			return result, e
		}
	}
	existing, saved, replay, e := p.AdmitJob(ctx, j, claim, key, request.hash, sealedToken, nonce, ciphertext, reserve...)
	if errors.Is(e, store.ErrIdempotencyConflict) {
		return result, rpcerr.Errf("conflict", "Idempotency key reused")
	}
	if errors.Is(e, sql.ErrNoRows) {
		return result, rpcerr.Errf("not_found", "Claim unavailable")
	}
	if e != nil {
		return result, e
	}
	if replay {
		return q.replayResult(existing, saved)
	}
	j = existing
	select {
	case q.wake <- struct{}{}:
	default:
	}
	if e = q.record(j, "ok", "", "enqueue"); e != nil {
		return result, e
	}
	return EnqueueResult{Job: j, ClaimToken: text, ClaimState: "live"}, nil
}
func claimHash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func (q *Queue) Status(ctx context.Context, jid string) (Job, error) {
	j, err := q.store.GetJob(ctx, jid)
	if errors.Is(err, store.ErrPublicationPending) {
		return Job{}, rpcerr.Errf("agent_error", "publication audit pending")
	}
	return j, err
}
func (q *Queue) List(ctx context.Context, f store.JobFilter) ([]Job, error) {
	return q.store.ListJobs(ctx, f)
}
func (q *Queue) PublishClaim(ctx context.Context, jid string, fields map[string]any) error {
	ctx, release, err := q.AdmitMutation(ctx)
	if err != nil {
		return err
	}
	defer release()
	if e := q.healthy(); e != nil {
		return e
	}
	if q.sealer == nil {
		return errors.New("jobs: sealer not configured")
	}
	raw, e := json.Marshal(fields)
	if e != nil {
		return e
	}
	defer clear(raw)
	s, e := q.sealer.Seal(raw)
	if e != nil {
		return e
	}
	return q.store.PublishClaim(ctx, jid, s.Nonce, s.Ciphertext)
}

func (q *Queue) PublishClaimOnce(ctx context.Context, jid string, fields map[string]any) error {
	if e := q.healthy(); e != nil {
		return e
	}
	if q.sealer == nil {
		return errors.New("jobs: sealer not configured")
	}
	raw, e := json.Marshal(fields)
	if e != nil {
		return e
	}
	defer clear(raw)
	sealed, e := q.sealer.Seal(raw)
	if e != nil {
		return e
	}
	p, ok := q.store.(interface {
		PublishClaimOnce(context.Context, string, []byte, []byte) error
	})
	if !ok {
		return errors.New("jobs: replayable claim store unavailable")
	}
	return p.PublishClaimOnce(ctx, jid, sealed.Nonce, sealed.Ciphertext)
}
func (q *Queue) Claim(ctx context.Context, jid, token string) (map[string]any, error) {
	if e := q.healthy(); e != nil {
		return nil, e
	}
	m, ok := MetadataFrom(ctx)
	if !ok || m.CreatedBy == "" {
		return nil, rpcerr.Errf("forbidden", "claim owner required")
	}
	if q.sealer == nil {
		return nil, errors.New("jobs: sealer not configured")
	}
	c, e := q.store.ConsumeClaim(ctx, jid, claimHash(token), m.CreatedBy)
	if errors.Is(e, sql.ErrNoRows) {
		if recovery, ok := q.store.(interface {
			ExpiredClaimInput(context.Context, string, string, string) (store.Operation, error)
			PublishExpiredClaim(context.Context, store.Operation, string, string, []byte, []byte) error
		}); ok {
			op, inputErr := recovery.ExpiredClaimInput(ctx, jid, claimHash(token), m.CreatedBy)
			if inputErr == nil {
				var projection any
				if op.Kind == store.WordPressInstall {
					credentials, err := q.openWordPressCredentials(ctx, op)
					if err != nil {
						return nil, err
					}
					projection = wordPressClaim(op, credentials)
				} else {
					credentials, err := q.openOperationCredentials(ctx, op)
					if err != nil {
						return nil, err
					}
					projection = map[string]string{"password": credentials.Password}
				}
				raw, inputErr := json.Marshal(projection)
				if inputErr != nil {
					return nil, inputErr
				}
				defer clear(raw)
				sealed, inputErr := q.sealer.Seal(raw)
				if inputErr != nil {
					return nil, inputErr
				}
				if inputErr = recovery.PublishExpiredClaim(ctx, op, claimHash(token), m.CreatedBy, sealed.Nonce, sealed.Ciphertext); inputErr != nil {
					return nil, inputErr
				}
				c, e = q.store.ConsumeClaim(ctx, jid, claimHash(token), m.CreatedBy)
			} else if !errors.Is(inputErr, sql.ErrNoRows) {
				return nil, inputErr
			}
		}
	}
	if errors.Is(e, store.ErrPublicationPending) {
		return nil, rpcerr.Errf("agent_error", "publication audit pending")
	}
	if e != nil {
		return nil, e
	}
	raw, e := q.sealer.Open(secret.Sealed{Nonce: c.Nonce, Ciphertext: c.Ciphertext})
	if e != nil {
		return nil, e
	}
	defer clear(raw)
	var fields map[string]any
	e = json.Unmarshal(raw, &fields)
	return fields, e
}

func (q *Queue) healthy() error {
	q.mu.Lock()
	err := q.publicationErr
	q.mu.Unlock()
	if err != nil {
		return err
	}
	if q.audit == nil {
		return errors.New("jobs: audit not configured")
	}
	return q.audit.Healthy()
}
