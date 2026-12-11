package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	ssvocab "github.com/c360studio/semengine/vocabulary"

	"github.com/c360studio/semmachina/internal/content"
	"github.com/c360studio/semmachina/internal/graphio"
	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

// Source is stamped on structural facts committed by the granter.
const Source = "knowledge-granter"

const (
	seedKnowledgeLookupLimit = 256
	seedKnowledgePrefixPage  = 256
)

var (
	knowledgeEntityType  = message.Type{Domain: payload.Domain, Category: "knowledge_grant_entity", Version: payload.SchemaVersion}
	revelationEntityType = message.Type{Domain: payload.Domain, Category: "revelation_receipt_entity", Version: payload.SchemaVersion}
)

// GraphStore is the create-or-verify and final turn-witness surface.
type GraphStore interface {
	CreateEntity(context.Context, string, *graph.EntityState) (graphio.CreateResult, error)
	GetEntity(context.Context, string) (*graph.EntityState, error)
	Reconcile(context.Context, projectioncontract.Target, string, []message.Triple) (*graph.EntityState, error)
}

// ArtifactStore keeps prose and aggregate receipts out of the graph.
type ArtifactStore interface {
	PutTestimony(context.Context, string, *content.Testimony) (content.Ref, error)
	PutKnowledgeReceipt(context.Context, string, *content.KnowledgeReceipt) (content.Ref, error)
}

// CompanionHintResetter conditionally resets a bonded companion's hint ladder
// when a newly committed runtime knowledge grant exceeds the bond's watermark.
type CompanionHintResetter interface {
	ResetHintForKnowledge(ctx context.Context, companionID string, knowledgeRev uint64) (bool, error)
}

type exactEntityGetter interface {
	GetEntityExact(context.Context, string) (*graph.EntityState, uint64, error)
}

type seedKnowledgeQueryer interface {
	EntitiesByPredicateValue(context.Context, string, string, int) ([]string, error)
	GetEntities(context.Context, []string) (graphio.BatchResult, error)
}

type prefixEntityQueryer interface {
	EntitiesWithPrefix(context.Context, string, string, int) (graphio.PrefixPage, error)
}

// GranterOption configures a Granter.
type GranterOption func(*Granter)

// WithCompanionHintResetter wires synchronous revision-fenced companion hint
// resets before turn.knowledge.ref is published.
func WithCompanionHintResetter(resetter CompanionHintResetter) GranterOption {
	return func(g *Granter) { g.resetter = resetter }
}

// Granter commits an already fully-read authorization snapshot.
type Granter struct {
	graph    GraphStore
	store    ArtifactStore
	resetter CompanionHintResetter
	now      func() time.Time
}

// NewGranter builds the deterministic component.
func NewGranter(graphStore GraphStore, artifacts ArtifactStore, opts ...GranterOption) (*Granter, error) {
	if graphStore == nil || artifacts == nil {
		return nil, errors.New("knowledge granter requires graph and artifact stores")
	}
	g := &Granter{graph: graphStore, store: artifacts, now: time.Now}
	for _, opt := range opts {
		if opt != nil {
			opt(g)
		}
	}
	return g, nil
}

// Grant authorizes the complete batch before beginning the ordered commit.
func (g *Granter) Grant(
	ctx context.Context, turnEntityID string, input Preflight, shares ShareAuthorizer,
) (content.Ref, error) {
	return g.GrantWithWitnesses(ctx, turnEntityID, input, shares, nil)
}

// GrantWithWitnesses authorizes the complete dual-recipient plan before writes.
func (g *Granter) GrantWithWitnesses(
	ctx context.Context, turnEntityID string, input Preflight,
	shares ShareAuthorizer, witnesses WitnessAuthorizer,
) (content.Ref, error) {
	plan, err := AuthorizeWithWitnesses(ctx, input, shares, witnesses)
	if err != nil {
		return content.Ref{}, err
	}
	return g.commit(ctx, turnEntityID, input.Decision, plan)
}

// GrantNotApplicable commits the deterministic non-mystery empty receipt.
func (g *Granter) GrantNotApplicable(ctx context.Context, turnID, turnEntityID string) (content.Ref, error) {
	receipt := &content.KnowledgeReceipt{TurnID: turnID, Status: content.KnowledgeNotApplicable}
	ref, err := g.store.PutKnowledgeReceipt(ctx, turnEntityID, receipt)
	if err != nil {
		return content.Ref{}, err
	}
	if err := g.writeTurnRef(ctx, turnEntityID, ref); err != nil {
		return content.Ref{}, err
	}
	return ref, nil
}

func (g *Granter) commit(
	ctx context.Context, turnEntityID string, decision *payload.CaseDecision, plan Plan,
) (content.Ref, error) {
	if decision == nil {
		return content.Ref{}, errors.New("knowledge commit requires a decision")
	}
	type derived struct {
		entry        Entry
		knowledgeID  string
		revelationID string
		testimonyID  string
		testimony    *content.Testimony
	}
	derivedEntries := make([]derived, 0, len(plan.Entries))
	for _, entry := range plan.Entries {
		knowledgeID, err := entityIDFor(entry.RecipientID, vocabulary.EntityKindKnowledge,
			framedID("knowledge-grant/v1", entry.RecipientID, entry.EvidenceID))
		if err != nil {
			return content.Ref{}, err
		}
		revelationID, err := entityIDFor(entry.RecipientID, vocabulary.EntityKindRevelation,
			framedID("revelation-receipt/v1", decision.TurnID, decision.DecisionID,
				entry.RecipientID, entry.EvidenceID))
		if err != nil {
			return content.Ref{}, err
		}
		d := derived{entry: entry, knowledgeID: knowledgeID, revelationID: revelationID}
		if entry.Testimony != nil {
			d.testimony = &content.Testimony{
				TurnID: decision.TurnID, DecisionID: decision.DecisionID,
				BeliefID: entry.Testimony.BeliefID, SourceActorID: entry.Testimony.SourceActorID,
				RecipientID: entry.RecipientID, EvidenceID: entry.EvidenceID,
				Stance: entry.Testimony.Stance, Prose: entry.Testimony.Prose,
			}
			d.testimonyID = content.TestimonyID(decision.TurnID, decision.DecisionID,
				d.testimony.BeliefID, entry.RecipientID, entry.EvidenceID)
		}
		derivedEntries = append(derivedEntries, d)
	}

	testimonyRefs := make(map[string]content.Ref, len(derivedEntries))
	for _, d := range derivedEntries {
		if d.testimony == nil {
			continue
		}
		ref, err := g.store.PutTestimony(ctx, d.testimonyID, d.testimony)
		if err != nil {
			return content.Ref{}, fmt.Errorf("store testimony: %w", err)
		}
		testimonyRefs[d.revelationID] = ref
	}

	at := g.now().UTC()
	grantRevisions := make([]uint64, len(derivedEntries))
	for i, d := range derivedEntries {
		wanted := entity(d.knowledgeID, knowledgeEntityType, at,
			fact(d.knowledgeID, vocabulary.WorldEntityKind, string(vocabulary.EntityKindKnowledge), at),
			fact(d.knowledgeID, vocabulary.KnowledgeActorHolder, d.entry.RecipientID, at),
			fact(d.knowledgeID, vocabulary.KnowledgeEvidenceRef, d.entry.EvidenceID, at))
		rev, err := g.createOrVerify(ctx, wanted)
		if err != nil {
			return content.Ref{}, fmt.Errorf("commit knowledge grant: %w", err)
		}
		grantRevisions[i] = rev
	}
	for _, d := range derivedEntries {
		triples := []message.Triple{
			fact(d.revelationID, vocabulary.WorldEntityKind, string(vocabulary.EntityKindRevelation), at),
			fact(d.revelationID, vocabulary.RevelationActorHolder, d.entry.RecipientID, at),
			fact(d.revelationID, vocabulary.RevelationEvidenceRef, d.entry.EvidenceID, at),
			fact(d.revelationID, vocabulary.RevelationTurnID, decision.TurnID, at),
		}
		if d.entry.Testimony != nil {
			triples = append(triples,
				fact(d.revelationID, vocabulary.RevelationSourceActor, d.entry.Testimony.SourceActorID, at),
				fact(d.revelationID, vocabulary.RevelationTestimonyRef, testimonyRefs[d.revelationID].String(), at))
		}
		if _, err := g.createOrVerify(ctx, entity(d.revelationID, revelationEntityType, at, triples...)); err != nil {
			return content.Ref{}, fmt.Errorf("commit revelation receipt: %w", err)
		}
	}

	if g.resetter != nil && len(derivedEntries) > 0 {
		grants := make([]committedGrant, len(derivedEntries))
		for i, d := range derivedEntries {
			grants[i] = committedGrant{
				recipientID: d.entry.RecipientID,
				evidenceID:  d.entry.EvidenceID,
				revision:    grantRevisions[i],
			}
		}
		if err := g.resetCompanionHints(ctx, grants); err != nil {
			return content.Ref{}, fmt.Errorf("reset companion hints: %w", err)
		}
	}

	entries := make([]content.KnowledgeReceiptEntry, 0, len(derivedEntries))
	for _, d := range derivedEntries {
		entries = append(entries, content.KnowledgeReceiptEntry{
			RecipientID: d.entry.RecipientID, EvidenceID: d.entry.EvidenceID,
			KnowledgeID: d.knowledgeID, RevelationID: d.revelationID,
			TestimonyRef: testimonyRefs[d.revelationID].String(),
		})
	}
	receipt := &content.KnowledgeReceipt{
		TurnID: decision.TurnID, DecisionID: decision.DecisionID,
		Status: content.KnowledgeCommitted, Entries: content.SortedKnowledgeEntries(entries),
	}
	ref, err := g.store.PutKnowledgeReceipt(ctx, turnEntityID, receipt)
	if err != nil {
		return content.Ref{}, fmt.Errorf("store aggregate knowledge receipt: %w", err)
	}
	if err := g.writeTurnRef(ctx, turnEntityID, ref); err != nil {
		return content.Ref{}, err
	}
	return ref, nil
}

type committedGrant struct {
	recipientID string
	evidenceID  string
	revision    uint64
}

func (g *Granter) resetCompanionHints(ctx context.Context, grants []committedGrant) error {
	seededByActor := make(map[string]map[string]bool)
	maxRevByActor := make(map[string]uint64)
	for _, grant := range grants {
		seeded, ok := seededByActor[grant.recipientID]
		if !ok {
			var err error
			seeded, err = g.authoredSeedEvidence(ctx, grant.recipientID)
			if err != nil {
				return err
			}
			seededByActor[grant.recipientID] = seeded
		}
		if seeded[grant.evidenceID] {
			continue
		}
		if grant.revision == 0 {
			return fmt.Errorf("knowledge grant for %s (%s) lacks an authoritative revision", grant.recipientID, grant.evidenceID)
		}
		if grant.revision > maxRevByActor[grant.recipientID] {
			maxRevByActor[grant.recipientID] = grant.revision
		}
	}
	actors := make([]string, 0, len(maxRevByActor))
	for actor := range maxRevByActor {
		actors = append(actors, actor)
	}
	slices.Sort(actors)
	for _, actor := range actors {
		if _, err := g.resetter.ResetHintForKnowledge(ctx, actor, maxRevByActor[actor]); err != nil {
			return err
		}
	}
	return nil
}

func (g *Granter) authoredSeedEvidence(ctx context.Context, recipientID string) (map[string]bool, error) {
	queryer, ok := g.graph.(seedKnowledgeQueryer)
	if !ok {
		return nil, errors.New("knowledge granter graph cannot inspect authored seed knowledge")
	}
	ids, err := queryer.EntitiesByPredicateValue(
		ctx, vocabulary.KnowledgeActorHolder.String(), recipientID, seedKnowledgeLookupLimit,
	)
	if err != nil {
		return nil, fmt.Errorf("query seed knowledge for %s: %w", recipientID, err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// SemEngine's predicate-value query stops early at the requested limit.
	// If the fast lookup filled its limit, switch to a complete paginated
	// prefix scan over the world's knowledge entities so absence of an authored
	// seed is authoritative even past 256 records on the same holder.
	if len(ids) >= seedKnowledgeLookupLimit {
		return g.authoredSeedEvidenceByPrefix(ctx, recipientID)
	}
	batch, err := queryer.GetEntities(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("hydrate seed knowledge for %s: %w", recipientID, err)
	}
	if len(batch.Missing) != 0 {
		return nil, fmt.Errorf("seed knowledge hydration for %s missing %d records", recipientID, len(batch.Missing))
	}
	seeded := make(map[string]bool)
	collectAuthoredSeedEvidence(batch.Entities, recipientID, seeded)
	return seeded, nil
}

func (g *Granter) authoredSeedEvidenceByPrefix(ctx context.Context, recipientID string) (map[string]bool, error) {
	prefixQueryer, ok := g.graph.(prefixEntityQueryer)
	if !ok {
		return nil, fmt.Errorf(
			"seed knowledge lookup for %s hit limit %d and graph cannot perform complete prefix enumeration",
			recipientID, seedKnowledgeLookupLimit,
		)
	}
	prefix, err := knowledgePrefixFor(recipientID)
	if err != nil {
		return nil, err
	}
	seeded := make(map[string]bool)
	seenCursors := make(map[string]bool)
	cursor := ""
	for {
		page, err := prefixQueryer.EntitiesWithPrefix(ctx, prefix, cursor, seedKnowledgePrefixPage)
		if err != nil {
			return nil, fmt.Errorf("enumerate seed knowledge for %s under %s: %w", recipientID, prefix, err)
		}
		collectAuthoredSeedEvidence(page.Entities, recipientID, seeded)
		if page.NextCursor == "" {
			return seeded, nil
		}
		if seenCursors[page.NextCursor] {
			return nil, fmt.Errorf("seed knowledge prefix enumeration for %s repeated cursor %q", recipientID, page.NextCursor)
		}
		seenCursors[page.NextCursor] = true
		cursor = page.NextCursor
	}
}

func collectAuthoredSeedEvidence(entities []graph.EntityState, recipientID string, seeded map[string]bool) {
	worldSchema := (&payload.WorldEntity{}).Schema()
	for i := range entities {
		rec := &entities[i]
		if !rec.MessageType.Equal(worldSchema) {
			continue
		}
		var kind, holder, ev string
		for _, triple := range rec.Triples {
			val, _ := triple.Object.(string)
			switch triple.Predicate {
			case vocabulary.WorldEntityKind.String():
				kind = val
			case vocabulary.KnowledgeActorHolder.String():
				holder = val
			case vocabulary.KnowledgeEvidenceRef.String():
				ev = val
			}
		}
		if kind == string(vocabulary.EntityKindKnowledge) && holder == recipientID && ev != "" {
			seeded[ev] = true
		}
	}
}

func knowledgePrefixFor(anchor string) (string, error) {
	parts := strings.Split(anchor, ".")
	if len(parts) != 6 {
		return "", fmt.Errorf("anchor %q is not a six-part entity id", anchor)
	}
	domain, ok := vocabulary.DomainForKind(vocabulary.EntityKindKnowledge)
	if !ok {
		return "", fmt.Errorf("entity kind %q has no ADR-102 domain", vocabulary.EntityKindKnowledge)
	}
	return strings.Join([]string{parts[0], parts[1], parts[2], domain, string(vocabulary.EntityKindKnowledge)}, "."), nil
}

func (g *Granter) createOrVerify(ctx context.Context, wanted *graph.EntityState) (uint64, error) {
	contract := projectioncontract.KnowledgeBirthContract
	if wanted.MessageType.Equal(revelationEntityType) {
		contract = projectioncontract.RevelationBirthContract
	}
	result, err := g.graph.CreateEntity(ctx, contract, wanted)
	if err == nil {
		if result.Entity == nil {
			return 0, fmt.Errorf("create entity %s returned no read-back", wanted.ID)
		}
		if err := exactEntitySemantics(result.Entity, wanted); err != nil {
			return 0, err
		}
		return result.Revision, nil
	}
	if !errors.Is(err, graphio.ErrEntityExists) {
		return 0, err
	}
	var (
		resident *graph.EntityState
		rev      uint64
		readErr  error
	)
	if exact, ok := g.graph.(exactEntityGetter); ok {
		resident, rev, readErr = exact.GetEntityExact(ctx, wanted.ID)
	} else {
		resident, readErr = g.graph.GetEntity(ctx, wanted.ID)
	}
	if readErr != nil {
		return 0, fmt.Errorf("verify existing entity %s: %w", wanted.ID, readErr)
	}
	if err := exactEntitySemantics(resident, wanted); err != nil {
		return 0, err
	}
	return rev, nil
}

func exactEntitySemantics(got, want *graph.EntityState) error {
	if want == nil {
		return errors.New("integrity verification requires an expected entity")
	}
	if got == nil || got.ID != want.ID {
		return fmt.Errorf("integrity mismatch for entity %s", want.ID)
	}
	if !got.MessageType.Equal(want.MessageType) {
		return fmt.Errorf("integrity mismatch for existing entity %s: message type %s, want %s",
			want.ID, got.MessageType, want.MessageType)
	}
	normalize := func(triples []message.Triple, resident bool) ([]string, error) {
		out := make([]string, 0, len(triples))
		for _, triple := range triples {
			// Referential-integrity markers are the only framework-owned facts
			// permitted beside the granter's exact semantic entity. A prefix test
			// would let arbitrary core.identity.* or provenance-shaped facts hide
			// here, so the exception is deliberately enumerated.
			if resident && frameworkManagedPredicate(triple.Predicate) {
				continue
			}
			object, err := json.Marshal(triple.Object)
			if err != nil {
				return nil, fmt.Errorf("encode %s object for exact verification: %w", triple.Predicate, err)
			}
			out = append(out, triple.Subject+"\x00"+triple.Predicate+"\x00"+string(object))
		}
		slices.Sort(out)
		return out, nil
	}
	gotTriples, err := normalize(got.Triples, true)
	if err != nil {
		return err
	}
	wantTriples, err := normalize(want.Triples, false)
	if err != nil {
		return err
	}
	if !slices.Equal(gotTriples, wantTriples) {
		return fmt.Errorf("integrity mismatch for existing entity %s", want.ID)
	}
	return nil
}

func frameworkManagedPredicate(predicate string) bool {
	return predicate == ssvocab.EntityIndexingProfile
}

func (g *Granter) writeTurnRef(ctx context.Context, turnEntityID string, ref content.Ref) error {
	at := g.now().UTC()
	desired := []message.Triple{fact(turnEntityID, vocabulary.TurnKnowledgeRef, ref.String(), at)}
	err := graphio.RetryRevisionConflict(ctx, func() error {
		_, reconcileErr := g.graph.Reconcile(ctx, projectioncontract.TurnKnowledge, turnEntityID, desired)
		return reconcileErr
	})
	if err != nil {
		return fmt.Errorf("record knowledge receipt on turn: %w", err)
	}
	return nil
}

func entity(id string, typ message.Type, at time.Time, triples ...message.Triple) *graph.EntityState {
	return &graph.EntityState{ID: id, MessageType: typ, UpdatedAt: at, Triples: triples}
}

func fact(subject string, predicate vocabulary.Predicate, object any, at time.Time) message.Triple {
	return message.Triple{Subject: subject, Predicate: predicate.String(), Object: object,
		Source: Source, Timestamp: at, Confidence: 1, Context: subject}
}

func entityIDFor(anchor string, kind vocabulary.EntityKind, instance string) (string, error) {
	parts := strings.Split(anchor, ".")
	if len(parts) != 6 {
		return "", fmt.Errorf("anchor %q is not a six-part entity id", anchor)
	}
	domain, ok := vocabulary.DomainForKind(kind)
	if !ok {
		return "", fmt.Errorf("entity kind %q has no ADR-102 domain", kind)
	}
	return vocabulary.ComposeEntityID(parts[0], parts[1], parts[2], domain, string(kind), instance)
}

func framedID(parts ...string) string {
	hash := sha256.New()
	var size [4]byte
	for _, part := range parts {
		binary.BigEndian.PutUint32(size[:], uint32(len(part)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(part))
	}
	return hex.EncodeToString(hash.Sum(nil))
}
