package projectioncontract_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/pkg/projection"

	"github.com/c360studio/semmachina/internal/payload"
	"github.com/c360studio/semmachina/internal/projectioncontract"
	"github.com/c360studio/semmachina/internal/vocabulary"
)

func TestContractsValidateAsACompleteRegisteredSet(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatal(err)
	}
	if err := projection.ValidateContracts(projectioncontract.Contracts()); err != nil {
		t.Fatalf("projection contracts: %v", err)
	}
}

func TestEffectTargetGroupsPartitionTheClosedWritableUnionByMutableFamily(t *testing.T) {
	want := vocabulary.EffectWritablePredicateStrings()
	var got []string
	wantTargets := []projectioncontract.Target{
		projectioncontract.EffectTargetAttributes,
		projectioncontract.EffectTargetStatus,
		projectioncontract.EffectTargetLocation,
		projectioncontract.EffectTargetRelationships,
	}
	for _, contract := range projectioncontract.Contracts() {
		if contract.Name != projectioncontract.EffectTargetContract {
			continue
		}
		if len(contract.Groups) != len(wantTargets) {
			t.Fatalf("effect contract groups = %+v", contract.Groups)
		}
		for index, group := range contract.Groups {
			if group.Name != wantTargets[index].Group || group.Mode != projection.ModeReconcile {
				t.Fatalf("effect group[%d] = %+v, want reconcile target %+v", index, group, wantTargets[index])
			}
			for _, predicate := range group.Predicates {
				target, ok := projectioncontract.EffectTargetForPredicate(vocabulary.Predicate(predicate))
				if !ok || target != wantTargets[index] {
					t.Fatalf("predicate %q resolves to %+v, %t; want %+v", predicate, target, ok, wantTargets[index])
				}
			}
			got = append(got, group.Predicates...)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("effect group union = %v, want %v", got, want)
	}
}

func TestOverlappingCompanionGroupsAreSeparateContracts(t *testing.T) {
	targets := []projectioncontract.Target{
		projectioncontract.TurnCompanionTrigger,
		projectioncontract.TurnCompanionResult,
	}
	if targets[0].Contract == targets[1].Contract {
		t.Fatal("overlapping companion groups share a contract; validation must reject overlapping predicates")
	}
}

func TestKnowledgeBirthContractsDeclareEveryFactWrittenAtCreation(t *testing.T) {
	tests := []struct {
		name     string
		contract string
		want     []string
	}{
		{
			name:     "knowledge",
			contract: projectioncontract.KnowledgeBirthContract,
			want: []string{
				vocabulary.WorldEntityKind.String(),
				vocabulary.KnowledgeActorHolder.String(),
				vocabulary.KnowledgeEvidenceRef.String(),
			},
		},
		{
			name:     "revelation",
			contract: projectioncontract.RevelationBirthContract,
			want: []string{
				vocabulary.WorldEntityKind.String(),
				vocabulary.RevelationEvidenceRef.String(),
				vocabulary.RevelationActorHolder.String(),
				vocabulary.RevelationTurnID.String(),
				vocabulary.RevelationSourceActor.String(),
				vocabulary.RevelationTestimonyRef.String(),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := projectioncontract.BirthPredicates(tc.contract); !slices.Equal(got, tc.want) {
				t.Fatalf("birth predicates = %v, want %v", got, tc.want)
			}
		})
	}
}

// spec: graph-projection-writes / Every production graph writer declares projection ownership
func TestCanonicalMutationClientAcceptsKnowledgeBirthFacts(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatal(err)
	}
	nc, err := natsclient.NewClient("nats://127.0.0.1:1")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	client, err := projection.NewMutationClient(projection.MutationClientConfig{
		NATS: nc, Contracts: projectioncontract.Contracts(), Timeout: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewMutationClient: %v", err)
	}
	at := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		contract   string
		id         string
		category   string
		kind       vocabulary.EntityKind
		predicates []vocabulary.Predicate
	}{
		{
			name: "knowledge", contract: projectioncontract.KnowledgeBirthContract,
			id: "c360.dep1.test.epistemic.knowledge.grant-1", category: "knowledge_grant_entity",
			kind:       vocabulary.EntityKindKnowledge,
			predicates: []vocabulary.Predicate{vocabulary.KnowledgeActorHolder, vocabulary.KnowledgeEvidenceRef},
		},
		{
			name: "revelation", contract: projectioncontract.RevelationBirthContract,
			id: "c360.dep1.test.epistemic.revelation.receipt-1", category: "revelation_receipt_entity",
			kind: vocabulary.EntityKindRevelation,
			predicates: []vocabulary.Predicate{
				vocabulary.RevelationEvidenceRef, vocabulary.RevelationActorHolder, vocabulary.RevelationTurnID,
				vocabulary.RevelationSourceActor, vocabulary.RevelationTestimonyRef,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			triples := []message.Triple{{Subject: tc.id, Predicate: vocabulary.WorldEntityKind.String(), Object: string(tc.kind)}}
			for _, predicate := range tc.predicates {
				triples = append(triples, message.Triple{Subject: tc.id, Predicate: predicate.String(), Object: "test-value"})
			}
			_, createErr := client.Create(context.Background(), projection.CreateMutation{
				Contract: tc.contract,
				Entity: &graph.EntityState{
					ID: tc.id, MessageType: message.Type{Domain: payload.Domain, Category: tc.category, Version: payload.SchemaVersion},
					UpdatedAt: at,
				},
				Triples: triples,
				Metadata: projection.MutationMetadata{
					RequestID: "birth-contract-proof", Source: "projection-contract-test", Timestamp: at,
				},
			})
			var mutationErr *projection.MutationError
			if !errors.As(createErr, &mutationErr) {
				t.Fatalf("Create reached disconnected transport with error %T, want MutationError: %v", createErr, createErr)
			}
			if mutationErr.Kind == projection.MutationInvalid {
				t.Fatalf("canonical mutation client rejected declared birth facts: %v", mutationErr)
			}
		})
	}
}

// spec: mystery-case / Authored mystery case is complete and protected
// spec: graph-projection-writes / Every production graph writer declares projection ownership
func TestContractsExcludeEveryProtectedMysteryPredicate(t *testing.T) {
	protected := map[string]bool{
		"case.solution.culprit": true,
		"case.solution.method":  true,
		"case.solution.motive":  true,
		"evidence.truth.status": true,
	}
	for _, p := range vocabulary.ImmutablePredicates() {
		if !protected[p.String()] {
			t.Fatalf("ImmutablePredicates() includes unexpected predicate %q; update explicit oracle", p)
		}
	}
	if len(vocabulary.ImmutablePredicates()) != len(protected) {
		t.Fatalf("ImmutablePredicates() count = %d, want %d", len(vocabulary.ImmutablePredicates()), len(protected))
	}
	for _, contract := range projectioncontract.Contracts() {
		for _, predicate := range contract.BirthPredicates {
			if protected[predicate] {
				t.Fatalf("contract %q birth predicates include protected predicate %q", contract.Name, predicate)
			}
		}
		for _, group := range contract.Groups {
			for _, predicate := range group.Predicates {
				if protected[predicate] {
					t.Fatalf("contract %q group %q includes protected predicate %q", contract.Name, group.Name, predicate)
				}
			}
		}
	}
}

// spec: graph-projection-writes / Scene salience reconciliation and chronicle birth declare projection ownership
// spec: chronicler / ObjectStore-first vignette, source-turn accusation routing, and audience-safe fields
func TestSceneSalienceAndChronicleBirthContractsValidateWithOptionalRollRef(t *testing.T) {
	if err := vocabulary.RegisterPredicates(); err != nil {
		t.Fatal(err)
	}
	wantSceneGroup := []string{
		vocabulary.SceneSalienceLevel.String(),
		vocabulary.SceneSalienceMarker.String(),
		vocabulary.SceneSalienceTurn.String(),
		vocabulary.SceneSalienceAt.String(),
	}
	if got := projectioncontract.Predicates(projectioncontract.SceneSalience); !slices.Equal(got, wantSceneGroup) {
		t.Fatalf("SceneSalience predicates = %v, want %v", got, wantSceneGroup)
	}

	wantChronicleBirth := []string{
		vocabulary.WorldEntityKind.String(),
		vocabulary.WorldEntityName.String(),
		vocabulary.WorldEntityDescription.String(),
		vocabulary.ChronicleVignetteRef.String(),
		vocabulary.ChronicleEntrySequence.String(),
		vocabulary.ChronicleSalienceLevel.String(),
		vocabulary.ChronicleSalienceMarker.String(),
		vocabulary.ChronicleSourceScene.String(),
		vocabulary.ChronicleSourceLocation.String(),
		vocabulary.ChronicleSourceActor.String(),
		vocabulary.ChronicleProvenanceTurnID.String(),
		vocabulary.ChronicleProvenanceNarrationRef.String(),
		vocabulary.ChronicleProvenanceVerdictRef.String(),
		vocabulary.ChronicleProvenanceRollRef.String(),
		vocabulary.ChronicleProvenanceEffectsRef.String(),
	}
	gotBirth := projectioncontract.BirthPredicates(projectioncontract.ChronicleBirthContract)
	if !slices.Equal(gotBirth, wantChronicleBirth) {
		t.Fatalf("ChronicleBirthContract predicates = %v, want %v", gotBirth, wantChronicleBirth)
	}
	if slices.Contains(gotBirth, "chronicle.entry.slug") {
		t.Fatal("ChronicleBirthContract must not store redundant chronicle.entry.slug")
	}

	nc, err := natsclient.NewClient("nats://127.0.0.1:1")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	client, err := projection.NewMutationClient(projection.MutationClientConfig{
		NATS: nc, Contracts: projectioncontract.Contracts(), Timeout: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewMutationClient: %v", err)
	}
	at := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
	chronicleID := "c360.dep1.test.world.chronicle.turn-act-1"
	for _, includeRollRef := range []bool{true, false} {
		name := "with-roll-ref"
		if !includeRollRef {
			name = "without-optional-roll-ref"
		}
		t.Run(name, func(t *testing.T) {
			triples := []message.Triple{
				{Subject: chronicleID, Predicate: vocabulary.WorldEntityKind.String(), Object: string(vocabulary.EntityKindChronicle)},
				{Subject: chronicleID, Predicate: vocabulary.WorldEntityName.String(), Object: "The Gatehouse Falls"},
				{Subject: chronicleID, Predicate: vocabulary.WorldEntityDescription.String(), Object: "Rook forced the gate."},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleVignetteRef.String(), Object: "obj://objectstore/chronicle/turn-act-1/vignette"},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleEntrySequence.String(), Object: int64(1)},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleSalienceLevel.String(), Object: string(vocabulary.SalienceHigh)},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleSalienceMarker.String(), Object: string(vocabulary.SalienceMarkerCriticalOutcome)},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleSourceScene.String(), Object: "c360.dep1.test.world.scene.gatehouse"},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleSourceLocation.String(), Object: "c360.dep1.test.world.location.gatehouse"},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleSourceActor.String(), Object: "c360.dep1.test.world.character.rook"},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleProvenanceTurnID.String(), Object: "turn-act-1"},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleProvenanceNarrationRef.String(), Object: "obj://objectstore/turn/turn-act-1/narration"},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleProvenanceVerdictRef.String(), Object: "obj://objectstore/turn/turn-act-1/verdict"},
				{Subject: chronicleID, Predicate: vocabulary.ChronicleProvenanceEffectsRef.String(), Object: "obj://objectstore/turn/turn-act-1/effects"},
			}
			if includeRollRef {
				triples = append(triples, message.Triple{
					Subject: chronicleID, Predicate: vocabulary.ChronicleProvenanceRollRef.String(),
					Object: "obj://objectstore/turn/turn-act-1/roll",
				})
			}
			_, createErr := client.Create(context.Background(), projection.CreateMutation{
				Contract: projectioncontract.ChronicleBirthContract,
				Entity: &graph.EntityState{
					ID:          chronicleID,
					MessageType: message.Type{Domain: payload.Domain, Category: payload.CategoryChronicleEntity, Version: payload.SchemaVersion},
					UpdatedAt:   at,
				},
				Triples: triples,
				Metadata: projection.MutationMetadata{
					RequestID: "chronicle-birth-proof", Source: "chronicler", Timestamp: at,
				},
			})
			var mutationErr *projection.MutationError
			if !errors.As(createErr, &mutationErr) {
				t.Fatalf("Create reached disconnected transport with error %T, want MutationError: %v", createErr, createErr)
			}
			if mutationErr.Kind == projection.MutationInvalid {
				t.Fatalf("canonical mutation client rejected ChronicleBirthContract (%s): %v", name, mutationErr)
			}
		})
	}
}
