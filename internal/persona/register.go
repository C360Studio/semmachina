package persona

import (
	"errors"
	"fmt"

	"github.com/c360studio/semmachina/internal/content"
)

// ArtifactStore is the durable home of everything the core personas produce.
type ArtifactStore interface {
	CaseDecisionStore
	VerdictStore
	NarrationStore
}

// The claim above, enforced by the compiler rather than by a doc comment.
var _ ArtifactStore = (*content.Store)(nil)

// RegisterTools wires all core persona terminal tools into registry against an
// explicitly injected VerdictContract. Registration is all-or-nothing.
func RegisterTools(
	registry *ToolRegistry,
	contract VerdictContract,
	store ArtifactStore,
	writer TurnWriter,
	opts ...ExecutorOption,
) error {
	if registry == nil {
		return errors.New("registering the persona tools requires a tool registry")
	}
	verdict, err := NewVerdictExecutor(contract, store, writer, opts...)
	if err != nil {
		return err
	}
	casekeeper, err := NewCaseDecisionExecutor(store, writer, opts...)
	if err != nil {
		return err
	}
	narration, err := NewNarrationExecutor(store, writer, opts...)
	if err != nil {
		return err
	}
	if err := registry.RegisterExecutor(casekeeper); err != nil {
		return fmt.Errorf("register the %s tool: %w", CaseDecisionToolName, err)
	}
	if err := registry.RegisterExecutor(verdict); err != nil {
		return fmt.Errorf("register the %s tool: %w", VerdictToolName, err)
	}
	if err := registry.RegisterExecutor(narration); err != nil {
		return fmt.Errorf("register the %s tool: %w", NarrationToolName, err)
	}
	return nil
}
