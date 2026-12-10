import {
	isCanonicalEntityId,
	isCanonicalPredicate,
	isLocationEntityId,
	isScopedEntityId,
	type DeploymentConfig,
	type DeploymentScope
} from './deployment-config';
import {
	isAuthorizedProjectionPrincipal,
	type AuthenticatedProjectionPrincipal
} from './projection-principal';

export const MAX_GRAPHQL_RESPONSE_BYTES = 1_048_576;
export const MAX_PATH_SEARCH_NODES = 500;
export const MAX_NEIGHBORS_PER_PLACE = MAX_PATH_SEARCH_NODES - 1;
export const DEFAULT_PROJECTION_DEADLINE_MS = 5000;
const MAX_TRIPLES_PER_ENTITY = 2048;
const LOCATION_KIND = 'world.entity.kind';
const LOCATION_NAME = 'world.entity.name';
const ENTITY_DESCRIPTION = 'world.entity.description';
const MAX_FACT_TEXT_BYTES = 512;
const LATITUDE = 'geo.location.latitude';
const LONGITUDE = 'geo.location.longitude';
const CONNECTS_TO = 'location.relation.connects-to';
const utf8Encoder = new TextEncoder();

function isValidFactText(value: unknown): value is string {
	if (typeof value !== 'string') return false;
	const bytes = utf8Encoder.encode(value).byteLength;
	return bytes >= 1 && bytes <= MAX_FACT_TEXT_BYTES;
}

// Authoritative entity-valued predicate sets matching internal/vocabulary/world.go
// (referenceObjectKinds / IsEntityReference) and runtime pointers in predicates.go.
export const KNOWN_LOCATION_REFERENCE_PREDICATES: ReadonlySet<string> = new Set([
	'world.location.current',
	'scene.location.current',
	'location.relation.connects-to'
]);

export const KNOWN_WORLD_REFERENCE_PREDICATES: ReadonlySet<string> = new Set([
	'player.character.current',
	'player.turn.current',
	'player.turn.resolved',
	'turn.action.player',
	'turn.action.scene',
	'world.relation.allied-with',
	'world.relation.hostile-to',
	'world.relation.knows',
	'world.relation.carries',
	'world.relation.owes-debt',
	'case.solution.culprit',
	'case.solution.method',
	'case.solution.motive',
	'case.member.suspect',
	'case.member.evidence',
	'case.member.timeline',
	'case.member.victim',
	'belief.actor.holder',
	'evidence.reveal.target',
	'belief.evidence.target',
	'knowledge.actor.holder',
	'knowledge.evidence.target',
	'revelation.evidence.target',
	'revelation.actor.holder',
	'revelation.source.actor',
	'companion.bond.player',
	'companion.bond.character'
]);

export const LOCATIONS_QUERY = `query SemMachinaLocations($prefix: String!, $limit: Int!, $cursor: String) {
  entitiesByPrefix(prefix: $prefix, limit: $limit, cursor: $cursor) {
    entities {
      id
      triples { subject predicate object }
    }
    next_cursor
  }
}`;

export const PATH_SEARCH_QUERY = `query SemMachinaLocationPaths($startEntity: String!, $direction: String!, $maxDepth: Int!, $maxNodes: Int!) {
  pathSearch(startEntity: $startEntity, direction: $direction, maxDepth: $maxDepth, maxNodes: $maxNodes) {
    entities { id depth }
    paths { from predicate to }
    truncated
  }
}`;

export const ENTITY_QUERY = `query SemMachinaEntity($id: String!) {
  entity(id: $id) {
    entity { id triples { subject predicate object } }
    kvRevision
  }
}`;

export type ProjectionErrorCode =
	| 'unauthorized'
	| 'scope_violation'
	| 'dangling_relationship'
	| 'projection_capacity_exceeded'
	| 'index_not_ready'
	| 'invalid_clock'
	| 'invalid_upstream'
	| 'upstream_unavailable';

export class ProjectionError extends Error {
	readonly code: ProjectionErrorCode;

	constructor(code: ProjectionErrorCode) {
		super(code);
		this.name = 'ProjectionError';
		this.code = code;
	}
}

export interface PlaceProjection {
	readonly id: string;
	readonly label: string;
	readonly position?: Readonly<{ latitude: number; longitude: number }>;
	readonly connections: readonly string[];
}

export type ClockProjection =
	| { readonly state: 'not_configured' }
	| {
			readonly state: 'configured';
			readonly label: string;
			readonly value: number;
			readonly unit: string;
	  };

export interface WorldProjection {
	readonly places: readonly PlaceProjection[];
	readonly clock: ClockProjection;
}

interface RawTriple {
	readonly subject: string;
	readonly predicate: string;
	readonly object: string | number | boolean;
}

interface ParsedLocation {
	readonly id: string;
	readonly label: string;
	readonly position?: Readonly<{ latitude: number; longitude: number }>;
	readonly authoredConnections: readonly string[];
}

interface PathEdge {
	readonly from: string;
	readonly to: string;
	readonly predicate: string;
}

type JsonRecord = Record<string, unknown>;

function record(value: unknown): JsonRecord | undefined {
	return typeof value === 'object' && value !== null && !Array.isArray(value)
		? (value as JsonRecord)
		: undefined;
}

export type TripleObjectValidationResult = 'ok' | 'malformed' | 'out_of_scope';

export const KNOWN_STRING_LITERAL_PREDICATES: ReadonlySet<string> = new Set([
	'campaign.seed.value',
	'campaign.template.id',
	'campaign.experience.persona-pack',
	'campaign.experience.mechanics-pack',
	'campaign.import.completed',
	'turn.action.ref',
	'turn.case-decision.ref',
	'turn.companion-decision.ref',
	'turn.companion-stage.ref',
	'turn.knowledge.ref',
	'turn.accusation.ref',
	'turn.case-progress.ref',
	'turn.verdict.ref',
	'turn.roll.ref',
	'turn.effects.batch',
	'turn.effects.ref',
	'turn.narration.ref',
	'turn.failure.ref',
	'case.lifecycle.event-id',
	'case.transition.at',
	'revelation.turn.id',
	'revelation.testimony.ref'
]);

const ENTITY_KIND_VALUES: ReadonlySet<string> = new Set([
	'character',
	'item',
	'scene',
	'location',
	'player',
	'case',
	'evidence',
	'event',
	'belief',
	'knowledge',
	'revelation',
	'companion-bond'
]);

const CHARACTER_STATUS_VALUES: ReadonlySet<string> = new Set([
	'healthy',
	'wounded',
	'exhausted',
	'frightened',
	'hidden',
	'restrained',
	'unconscious',
	'dead'
]);

const CASE_PHASE_VALUES: ReadonlySet<string> = new Set([
	'cold_open',
	'discovery',
	'investigation',
	'accusation',
	'denouement'
]);

const CASE_LIFECYCLE_EVENT_KIND_VALUES: ReadonlySet<string> = new Set([
	'body-observed',
	'investigation-started',
	'accusation-submitted',
	'accusation-correct'
]);

const CASE_TRANSITION_SOURCE_VALUES: ReadonlySet<string> = new Set([
	'rule',
	'operator',
	'component',
	'framework'
]);

const EVIDENCE_TRUTH_STATUS_VALUES: ReadonlySet<string> = new Set(['clue', 'red-herring']);

const EVIDENCE_REVEAL_KIND_VALUES: ReadonlySet<string> = new Set(['observe', 'investigate']);

const BELIEF_STANCE_VALUES: ReadonlySet<string> = new Set(['affirms', 'denies', 'uncertain']);

const COMPANION_POLICY_VALUES: ReadonlySet<string> = new Set(['reactive', 'bounded-initiative']);

export const KNOWN_HINT_LEVEL_VALUES: ReadonlySet<string> = new Set([
	'nudge',
	'connect',
	'next-step'
]);

const TURN_PHASE_VALUES: ReadonlySet<string> = new Set([
	'accepted',
	'interpreting',
	'adjudicating',
	'resolving',
	'applying',
	'companion',
	'narrating',
	'complete',
	'failed'
]);

const CASE_DECISION_KIND_VALUES: ReadonlySet<string> = new Set([
	'observe',
	'investigate',
	'question',
	'share',
	'request_hint',
	'accuse',
	'other'
]);

const COMPANION_TRIGGER_KIND_VALUES: ReadonlySet<string> = new Set([
	'none',
	'player-hint',
	'warning'
]);

const COMPANION_TRIGGER_SOURCE_VALUES: ReadonlySet<string> = new Set([
	'none',
	'case-decision',
	'resolved-risk'
]);

const PLAUSIBILITY_VALUES: ReadonlySet<string> = new Set([
	'impossible',
	'unlikely',
	'plausible',
	'certain'
]);

const RISK_VALUES: ReadonlySet<string> = new Set(['none', 'low', 'moderate', 'high']);

const CONSEQUENCE_VALUES: ReadonlySet<string> = new Set([
	'none',
	'setback',
	'harm',
	'cost',
	'complication',
	'escalation'
]);

const OUTCOME_BAND_VALUES: ReadonlySet<string> = new Set(['auto', 'miss', 'partial', 'full']);

const FAILURE_REASON_VALUES: ReadonlySet<string> = new Set([
	'effect-invalid',
	'effect-entity-missing',
	'effect-entity-kind',
	'effect-commit-incomplete',
	'persona-cap-exhausted',
	'persona-loop-failed',
	'turn-stranded',
	'knowledge-unauthorized',
	'accusation-invalid',
	'case-progress-invalid'
]);

// Closed string vocabularies mirroring internal/vocabulary/*.go and internal/payload/casedecision.go.
export const KNOWN_CLOSED_STRING_PREDICATES: ReadonlyMap<string, ReadonlySet<string>> = new Map([
	[LOCATION_KIND, ENTITY_KIND_VALUES],
	['character.status.current', CHARACTER_STATUS_VALUES],
	['evidence.truth.status', EVIDENCE_TRUTH_STATUS_VALUES],
	['evidence.reveal.phase', CASE_PHASE_VALUES],
	['evidence.reveal.kind', EVIDENCE_REVEAL_KIND_VALUES],
	['belief.stance.current', BELIEF_STANCE_VALUES],
	['companion.candidate.policy', COMPANION_POLICY_VALUES],
	['companion.bond.policy', COMPANION_POLICY_VALUES],
	['companion.bond.hint-level', KNOWN_HINT_LEVEL_VALUES],
	['case.lifecycle.phase', CASE_PHASE_VALUES],
	['case.lifecycle.from-phase', CASE_PHASE_VALUES],
	['case.lifecycle.to-phase', CASE_PHASE_VALUES],
	['case.transition.source', CASE_TRANSITION_SOURCE_VALUES],
	['case.transition.from', CASE_PHASE_VALUES],
	['case.lifecycle.event-kind', CASE_LIFECYCLE_EVENT_KIND_VALUES],
	['turn.phase.current', TURN_PHASE_VALUES],
	['turn.case-decision.kind', CASE_DECISION_KIND_VALUES],
	['turn.companion.trigger-kind', COMPANION_TRIGGER_KIND_VALUES],
	['turn.companion.trigger-source', COMPANION_TRIGGER_SOURCE_VALUES],
	['turn.verdict.plausibility', PLAUSIBILITY_VALUES],
	['turn.verdict.risk', RISK_VALUES],
	['turn.verdict.consequence', CONSEQUENCE_VALUES],
	['turn.roll.band', OUTCOME_BAND_VALUES],
	['turn.failure.reason', FAILURE_REASON_VALUES]
]);

export const KNOWN_ORDINAL_LITERAL_PREDICATES: ReadonlySet<string> = new Set([
	'case.requirement.suspects',
	'case.requirement.evidence',
	'case.timeline.order',
	'turn.resume.attempts'
]);

export const KNOWN_INTEGER_LITERAL_PREDICATES: ReadonlySet<string> = new Set([
	'character.attribute.health',
	'character.attribute.stamina',
	'character.attribute.resolve',
	'item.attribute.quantity',
	'scene.attribute.tension',
	'turn.roll.total'
]);

export const KNOWN_BOOLEAN_LITERAL_PREDICATES: ReadonlySet<string> = new Set([
	'turn.verdict.requires-roll'
]);

export function validateDeclaredTripleObject(
	predicate: string,
	object: unknown,
	scope: DeploymentScope
): TripleObjectValidationResult {
	if (KNOWN_LOCATION_REFERENCE_PREDICATES.has(predicate)) {
		if (typeof object !== 'string' || !isCanonicalEntityId(object)) return 'malformed';
		return isLocationEntityId(object, scope.locationPrefix) ? 'ok' : 'out_of_scope';
	}
	if (KNOWN_WORLD_REFERENCE_PREDICATES.has(predicate)) {
		if (typeof object !== 'string' || !isCanonicalEntityId(object)) return 'malformed';
		return isScopedEntityId(object, scope.basePrefix) ? 'ok' : 'out_of_scope';
	}
	const closedStrings = KNOWN_CLOSED_STRING_PREDICATES.get(predicate);
	if (closedStrings !== undefined) {
		return typeof object === 'string' && closedStrings.has(object) ? 'ok' : 'malformed';
	}
	if (predicate === LATITUDE) {
		return typeof object === 'number' && Number.isFinite(object) && object >= -90 && object <= 90
			? 'ok'
			: 'malformed';
	}
	if (predicate === LONGITUDE) {
		return typeof object === 'number' && Number.isFinite(object) && object >= -180 && object <= 180
			? 'ok'
			: 'malformed';
	}
	if (predicate === LOCATION_NAME || predicate === ENTITY_DESCRIPTION) {
		return isValidFactText(object) ? 'ok' : 'malformed';
	}
	if (KNOWN_STRING_LITERAL_PREDICATES.has(predicate)) {
		return typeof object === 'string' ? 'ok' : 'malformed';
	}
	if (KNOWN_ORDINAL_LITERAL_PREDICATES.has(predicate)) {
		return typeof object === 'number' && Number.isSafeInteger(object) && object >= 1
			? 'ok'
			: 'malformed';
	}
	if (KNOWN_INTEGER_LITERAL_PREDICATES.has(predicate)) {
		return typeof object === 'number' && Number.isSafeInteger(object) ? 'ok' : 'malformed';
	}
	if (KNOWN_BOOLEAN_LITERAL_PREDICATES.has(predicate)) {
		return typeof object === 'boolean' ? 'ok' : 'malformed';
	}
	if (
		typeof object === 'string' ||
		typeof object === 'boolean' ||
		(typeof object === 'number' && Number.isFinite(object))
	) {
		return 'ok';
	}
	return 'malformed';
}

function parseRawTriple(value: unknown, entityId: string, scope: DeploymentScope): RawTriple {
	const candidate = record(value);
	if (
		candidate === undefined ||
		Object.keys(candidate).length !== 3 ||
		!Object.hasOwn(candidate, 'subject') ||
		!Object.hasOwn(candidate, 'predicate') ||
		!Object.hasOwn(candidate, 'object')
	) {
		throw new ProjectionError('invalid_upstream');
	}
	const { subject, predicate, object } = candidate;
	if (
		typeof subject !== 'string' ||
		subject !== entityId ||
		typeof predicate !== 'string' ||
		!isCanonicalPredicate(predicate)
	) {
		throw new ProjectionError('invalid_upstream');
	}
	const verdict = validateDeclaredTripleObject(predicate, object, scope);
	if (verdict === 'out_of_scope') throw new ProjectionError('scope_violation');
	if (verdict === 'malformed') throw new ProjectionError('invalid_upstream');
	return { subject, predicate, object: object as string | number | boolean };
}

function parseRawEntity(
	value: unknown,
	scope: DeploymentScope,
	expectedId?: string
): { id: string; triples: RawTriple[] } {
	const candidate = record(value);
	if (
		candidate === undefined ||
		typeof candidate.id !== 'string' ||
		!Array.isArray(candidate.triples)
	) {
		throw new ProjectionError('invalid_upstream');
	}
	if (expectedId !== undefined && candidate.id !== expectedId) {
		throw new ProjectionError('scope_violation');
	}
	if (candidate.triples.length > MAX_TRIPLES_PER_ENTITY) {
		throw new ProjectionError('projection_capacity_exceeded');
	}
	return {
		id: candidate.id,
		triples: candidate.triples.map((triple) =>
			parseRawTriple(triple, candidate.id as string, scope)
		)
	};
}

function oneTriple(triples: RawTriple[], predicate: string): RawTriple {
	const matches = triples.filter((triple) => triple.predicate === predicate);
	if (matches.length !== 1) throw new ProjectionError('invalid_upstream');
	return matches[0];
}

function parseLocation(value: unknown, scope: DeploymentScope): ParsedLocation {
	const entity = parseRawEntity(value, scope);
	if (!isLocationEntityId(entity.id, scope.locationPrefix)) {
		throw new ProjectionError('scope_violation');
	}
	const kind = oneTriple(entity.triples, LOCATION_KIND);
	const name = oneTriple(entity.triples, LOCATION_NAME);
	if (kind.object !== 'location') {
		throw new ProjectionError('invalid_upstream');
	}
	if (!isValidFactText(name.object)) {
		throw new ProjectionError('invalid_upstream');
	}

	const latitudeFacts = entity.triples.filter((triple) => triple.predicate === LATITUDE);
	const longitudeFacts = entity.triples.filter((triple) => triple.predicate === LONGITUDE);
	if (latitudeFacts.length !== longitudeFacts.length || latitudeFacts.length > 1) {
		throw new ProjectionError('invalid_upstream');
	}
	let position: ParsedLocation['position'];
	if (latitudeFacts.length === 1) {
		const latitude = latitudeFacts[0].object;
		const longitude = longitudeFacts[0].object;
		if (
			typeof latitude !== 'number' ||
			!Number.isFinite(latitude) ||
			latitude < -90 ||
			latitude > 90 ||
			typeof longitude !== 'number' ||
			!Number.isFinite(longitude) ||
			longitude < -180 ||
			longitude > 180
		) {
			throw new ProjectionError('invalid_upstream');
		}
		position = Object.freeze({ latitude, longitude });
	}

	const authoredConnections: string[] = [];
	for (const triple of entity.triples.filter((candidate) => candidate.predicate === CONNECTS_TO)) {
		if (
			typeof triple.object !== 'string' ||
			!isLocationEntityId(triple.object, scope.locationPrefix) ||
			authoredConnections.includes(triple.object)
		) {
			throw new ProjectionError('scope_violation');
		}
		authoredConnections.push(triple.object);
	}
	return Object.freeze({
		id: entity.id,
		label: name.object,
		...(position === undefined ? {} : { position }),
		authoredConnections: Object.freeze(authoredConnections.sort())
	});
}

function parseEdge(value: unknown, scope: DeploymentScope): PathEdge {
	const candidate = record(value);
	if (
		candidate === undefined ||
		Object.keys(candidate).length !== 3 ||
		!Object.hasOwn(candidate, 'from') ||
		!Object.hasOwn(candidate, 'to') ||
		!Object.hasOwn(candidate, 'predicate') ||
		typeof candidate.from !== 'string' ||
		typeof candidate.to !== 'string' ||
		typeof candidate.predicate !== 'string'
	) {
		throw new ProjectionError('invalid_upstream');
	}
	if (
		!isScopedEntityId(candidate.from, scope.basePrefix) ||
		!isScopedEntityId(candidate.to, scope.basePrefix)
	) {
		throw new ProjectionError('scope_violation');
	}
	if (!isCanonicalPredicate(candidate.predicate)) {
		throw new ProjectionError('invalid_upstream');
	}
	return { from: candidate.from, to: candidate.to, predicate: candidate.predicate };
}

function abortable<T>(operation: Promise<T>, signal: AbortSignal): Promise<T> {
	if (signal.aborted) return Promise.reject(new ProjectionError('upstream_unavailable'));
	return new Promise<T>((resolve, reject) => {
		const abort = () => reject(new ProjectionError('upstream_unavailable'));
		signal.addEventListener('abort', abort, { once: true });
		operation.then(
			(value) => {
				signal.removeEventListener('abort', abort);
				resolve(value);
			},
			(error: unknown) => {
				signal.removeEventListener('abort', abort);
				reject(error);
			}
		);
	});
}

async function readBoundedJson(response: Response, signal: AbortSignal): Promise<unknown> {
	const contentLength = response.headers.get('content-length');
	if (contentLength !== null && Number(contentLength) > MAX_GRAPHQL_RESPONSE_BYTES) {
		throw new ProjectionError('projection_capacity_exceeded');
	}
	if (response.body === null) throw new ProjectionError('invalid_upstream');
	const reader = response.body.getReader();
	const decoder = new TextDecoder();
	let bytes = 0;
	let text = '';
	try {
		while (true) {
			const { done, value } = await abortable(reader.read(), signal);
			if (done) break;
			bytes += value.byteLength;
			if (bytes > MAX_GRAPHQL_RESPONSE_BYTES) {
				await reader.cancel();
				throw new ProjectionError('projection_capacity_exceeded');
			}
			text += decoder.decode(value, { stream: true });
		}
		text += decoder.decode();
	} catch (error) {
		if (signal.aborted) void reader.cancel();
		if (error instanceof ProjectionError) throw error;
		throw new ProjectionError('upstream_unavailable');
	}
	try {
		return JSON.parse(text);
	} catch {
		throw new ProjectionError('invalid_upstream');
	}
}

const ALLOWED_ENVELOPE_ROOT_KEYS: ReadonlySet<string> = new Set(['data', 'errors', 'extensions']);

function extractGraphQLField(document: unknown, field: string): unknown {
	const root = record(document);
	if (root === undefined) throw new ProjectionError('invalid_upstream');
	if (!Object.keys(root).every((key) => ALLOWED_ENVELOPE_ROOT_KEYS.has(key))) {
		throw new ProjectionError('invalid_upstream');
	}
	if ('errors' in root && (!Array.isArray(root.errors) || root.errors.length > 0)) {
		if (
			Array.isArray(root.errors) &&
			root.errors.length > 0 &&
			root.errors.every((value) => {
				const error = record(value);
				const extensions = record(error?.extensions);
				return (
					extensions?.code === 'index_not_ready' &&
					(extensions.class === undefined || extensions.class === 'transient')
				);
			})
		) {
			throw new ProjectionError('index_not_ready');
		}
		throw new ProjectionError('invalid_upstream');
	}
	if ('extensions' in root && root.extensions !== undefined) {
		const extensions = record(root.extensions);
		if (extensions === undefined) throw new ProjectionError('invalid_upstream');
		if (!Object.keys(extensions).every((key) => key === 'damagedEntities')) {
			throw new ProjectionError('invalid_upstream');
		}
		if (
			'damagedEntities' in extensions &&
			(typeof extensions.damagedEntities !== 'number' ||
				!Number.isInteger(extensions.damagedEntities) ||
				extensions.damagedEntities !== 0)
		) {
			throw new ProjectionError('invalid_upstream');
		}
	}
	const data = record(root.data);
	if (data === undefined || Object.keys(data).length !== 1 || !Object.hasOwn(data, field)) {
		throw new ProjectionError('invalid_upstream');
	}
	return data[field];
}

function createGraphQLClient(config: DeploymentConfig, fetcher: typeof fetch) {
	return async (
		query: string,
		variables: JsonRecord,
		field: string,
		signal: AbortSignal
	): Promise<unknown> => {
		let response: Response;
		const headers: Record<string, string> = {
			accept: 'application/json',
			'content-type': 'application/json'
		};
		if (config.graphql.authentication.kind === 'bearer') {
			headers.authorization = `Bearer ${config.graphql.authentication.token}`;
		}
		try {
			response = await abortable(
				fetcher(config.graphql.endpoint, {
					method: 'POST',
					headers,
					body: JSON.stringify({ query, variables }),
					redirect: 'error',
					signal
				}),
				signal
			);
		} catch {
			throw new ProjectionError('upstream_unavailable');
		}
		if (!response.ok) throw new ProjectionError('upstream_unavailable');
		const contentType = response.headers.get('content-type')?.toLowerCase() ?? '';
		if (!contentType.startsWith('application/json')) throw new ProjectionError('invalid_upstream');
		return extractGraphQLField(await readBoundedJson(response, signal), field);
	};
}

export interface ProjectionAdapterOptions {
	readonly deadlineMs?: number;
}

export function createWorldProjectionAdapter(
	config: DeploymentConfig,
	fetcher: typeof fetch,
	options: ProjectionAdapterOptions = {}
) {
	const deadlineMs = options.deadlineMs ?? config.graphql.projectionDeadlineMs;
	if (!Number.isInteger(deadlineMs) || deadlineMs < 1 || deadlineMs > 30_000) {
		throw new Error('invalid projection deadline');
	}
	const query = createGraphQLClient(config, fetcher);
	const scope = config.scope;

	async function queryPathSearch(
		location: ParsedLocation,
		knownIds: ReadonlySet<string>,
		signal: AbortSignal
	) {
		const raw = await query(
			PATH_SEARCH_QUERY,
			{
				startEntity: location.id,
				direction: 'outgoing',
				maxDepth: 1,
				maxNodes: MAX_PATH_SEARCH_NODES
			},
			'pathSearch',
			signal
		);
		const result = record(raw);
		if (
			result === undefined ||
			Object.keys(result).length !== 3 ||
			!Object.hasOwn(result, 'entities') ||
			!Object.hasOwn(result, 'paths') ||
			!Object.hasOwn(result, 'truncated') ||
			!Array.isArray(result.entities) ||
			!Array.isArray(result.paths) ||
			typeof result.truncated !== 'boolean'
		) {
			throw new ProjectionError('invalid_upstream');
		}
		if (result.truncated) throw new ProjectionError('projection_capacity_exceeded');
		if (result.entities.length > MAX_PATH_SEARCH_NODES) {
			throw new ProjectionError('projection_capacity_exceeded');
		}
		if (result.entities.length === 0 || result.paths.length !== result.entities.length) {
			throw new ProjectionError('invalid_upstream');
		}
		const start = record(result.entities[0]);
		if (
			start === undefined ||
			Object.keys(start).length !== 2 ||
			start.id !== location.id ||
			start.depth !== 0 ||
			!Array.isArray(result.paths[0]) ||
			result.paths[0].length !== 0
		) {
			throw new ProjectionError('invalid_upstream');
		}

		const connections = new Set<string>();
		const seenNodes = new Set<string>([location.id]);
		for (let index = 1; index < result.entities.length; index += 1) {
			const node = record(result.entities[index]);
			if (
				node === undefined ||
				Object.keys(node).length !== 2 ||
				typeof node.id !== 'string' ||
				node.depth !== 1
			) {
				throw new ProjectionError('invalid_upstream');
			}
			if (!isScopedEntityId(node.id, scope.basePrefix)) {
				throw new ProjectionError('scope_violation');
			}
			if (seenNodes.has(node.id)) throw new ProjectionError('invalid_upstream');
			seenNodes.add(node.id);

			const path = result.paths[index];
			if (!Array.isArray(path) || path.length !== 1) {
				throw new ProjectionError('invalid_upstream');
			}
			const edge = parseEdge(path[0], scope);
			if (edge.from !== location.id || edge.to !== node.id) {
				throw new ProjectionError('invalid_upstream');
			}
			if (edge.predicate !== CONNECTS_TO) continue;
			if (
				!isLocationEntityId(edge.from, scope.locationPrefix) ||
				!isLocationEntityId(edge.to, scope.locationPrefix)
			) {
				throw new ProjectionError('scope_violation');
			}
			if (!knownIds.has(edge.to)) throw new ProjectionError('dangling_relationship');
			if (connections.has(edge.to)) throw new ProjectionError('invalid_upstream');
			connections.add(edge.to);
		}
		const projected = [...connections].sort();
		if (
			projected.length !== location.authoredConnections.length ||
			projected.some((value, index) => value !== location.authoredConnections[index])
		) {
			throw new ProjectionError('invalid_upstream');
		}
		return Object.freeze(projected);
	}

	async function projectClock(signal: AbortSignal): Promise<ClockProjection> {
		const clock = config.clock;
		if (clock.state === 'not_configured') return Object.freeze({ state: 'not_configured' });
		const rawExact = await query(ENTITY_QUERY, { id: clock.entityId }, 'entity', signal);
		if (!isScopedEntityId(clock.entityId, scope.basePrefix) || rawExact === null) {
			throw new ProjectionError('invalid_clock');
		}
		let entity: ReturnType<typeof parseRawEntity>;
		try {
			const exact = record(rawExact);
			if (
				exact === undefined ||
				Object.keys(exact).length !== 2 ||
				!Object.hasOwn(exact, 'entity') ||
				!Object.hasOwn(exact, 'kvRevision') ||
				typeof exact.kvRevision !== 'number' ||
				!Number.isSafeInteger(exact.kvRevision) ||
				exact.kvRevision < 1
			) {
				throw new ProjectionError('invalid_clock');
			}
			entity = parseRawEntity(exact.entity, scope, clock.entityId);
		} catch (error) {
			if (error instanceof ProjectionError && error.code === 'scope_violation') throw error;
			throw new ProjectionError('invalid_clock');
		}
		const facts = entity.triples.filter((triple) => triple.predicate === clock.predicate);
		if (
			facts.length !== 1 ||
			typeof facts[0].object !== 'number' ||
			!Number.isFinite(facts[0].object)
		) {
			throw new ProjectionError('invalid_clock');
		}
		return Object.freeze({
			state: 'configured',
			label: clock.label,
			value: facts[0].object,
			unit: clock.unit
		});
	}

	return Object.freeze({
		scope,
		async projectWorld(principal: AuthenticatedProjectionPrincipal): Promise<WorldProjection> {
			if (!isAuthorizedProjectionPrincipal(principal, config)) {
				throw new ProjectionError('unauthorized');
			}
			const controller = new AbortController();
			const deadline = setTimeout(() => controller.abort(), deadlineMs);
			try {
				const rawLocations: unknown[] = [];
				const seenCursors = new Set<string>();
				let cursor: string | null = null;
				for (let pageNumber = 0; ; pageNumber += 1) {
					if (pageNumber >= config.graphql.placePageLimit) {
						throw new ProjectionError('projection_capacity_exceeded');
					}
					const rawPage = await query(
						LOCATIONS_QUERY,
						{
							prefix: scope.locationPrefix,
							limit: config.graphql.placePageSize,
							cursor
						},
						'entitiesByPrefix',
						controller.signal
					);
					const page = record(rawPage);
					const pageKeys = page === undefined ? [] : Object.keys(page);
					if (
						page === undefined ||
						!pageKeys.every((key) => key === 'entities' || key === 'next_cursor') ||
						!pageKeys.includes('entities') ||
						!pageKeys.includes('next_cursor') ||
						!Array.isArray(page.entities) ||
						!(
							page.next_cursor === null ||
							(typeof page.next_cursor === 'string' && page.next_cursor !== '')
						)
					) {
						throw new ProjectionError('invalid_upstream');
					}
					if (page.entities.length > config.graphql.placePageSize) {
						throw new ProjectionError('projection_capacity_exceeded');
					}
					rawLocations.push(...page.entities);
					if (rawLocations.length >= config.graphql.placeLimit) {
						throw new ProjectionError('projection_capacity_exceeded');
					}
					const nextCursor = page.next_cursor;
					if (nextCursor === null) break;
					if (page.entities.length === 0 || seenCursors.has(nextCursor)) {
						throw new ProjectionError('invalid_upstream');
					}
					seenCursors.add(nextCursor);
					cursor = nextCursor;
				}
				const locations = rawLocations
					.map((value) => parseLocation(value, scope))
					.sort((a, b) => a.id.localeCompare(b.id));
				const knownIds = new Set(locations.map((location) => location.id));
				if (knownIds.size !== locations.length) throw new ProjectionError('invalid_upstream');
				for (const location of locations) {
					if (location.authoredConnections.some((target) => !knownIds.has(target))) {
						throw new ProjectionError('dangling_relationship');
					}
				}
				const places: PlaceProjection[] = [];
				for (const location of locations) {
					const connections = await queryPathSearch(location, knownIds, controller.signal);
					places.push(
						Object.freeze({
							id: location.id,
							label: location.label,
							...(location.position === undefined ? {} : { position: location.position }),
							connections
						})
					);
				}
				return Object.freeze({
					places: Object.freeze(places),
					clock: await projectClock(controller.signal)
				});
			} finally {
				clearTimeout(deadline);
			}
		}
	});
}
