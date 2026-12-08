package persona

// Wire coordinates for SemMachina's owned bounded persona runner on AGENT.
//
// Three layers agree on these subjects:
//   - stage spawners publish payload.TaskMessage onto agent.task.<role>;
//   - persona.Runner consumes agent.task.* and publishes payload.ModelCallEvent
//     onto agent.spend.<role> and payload.LoopFailedEvent onto agent.failed.<loop_id>;
//   - stage.LoopFailureWatcher consumes agent.failed.* and resume.WorkQueues
//     inspects the durable agent.task.* consumer's acknowledgement floor.
const (
	// TaskStream is the JetStream stream carrying persona tasks, spend events,
	// and terminal loop-failure notifications.
	TaskStream = "AGENT"
	// TaskSubjectPrefix is the per-role persona task subject prefix.
	TaskSubjectPrefix = "agent.task."
	// TaskSubjectFilter is the subject filter bound by persona.Runner and
	// inspected by resume.WorkQueues.
	TaskSubjectFilter = TaskSubjectPrefix + "*"
	// AgentSubjectFilter captures all persona runner subjects (tasks, spend,
	// and failures) on the AGENT stream.
	AgentSubjectFilter = "agent.>"
	// SpendSubjectFilter matches attributable per-call spend events (M7).
	SpendSubjectFilter = SpendSubjectPrefix + "*"
)

// AgentStreamSubjects returns the subject patterns the AGENT stream must capture.
func AgentStreamSubjects() []string {
	return []string{AgentSubjectFilter}
}

// TaskSubjectFor returns the subject a role's tasks are published on.
func TaskSubjectFor(role Role) string { return TaskSubjectPrefix + string(role) }
