import { describe, expect, it, vi } from 'vitest';

import type { ClockConfig, DeploymentScope } from './deployment-config';
import { projectClockFact, type ClockProjectionError } from './clock-projection';

const scope: DeploymentScope = Object.freeze({
	organization: 'c360',
	platform: 'semmachina',
	worldNamespace: 'world1',
	template: 'village',
	basePrefix: 'c360.semmachina.world1',
	locationPrefix: 'c360.semmachina.world1.world.location'
});
const entityId = `${scope.basePrefix}.engine.campaign.clock`;
const predicate = 'campaign.clock.current';
const configured: ClockConfig = Object.freeze({
	state: 'configured',
	entityId,
	predicate,
	label: 'Village time',
	unit: 'minute',
	valueType: 'number'
});

function rawClock(
	value: unknown = 317,
	overrides: Readonly<Record<string, unknown>> = {}
): unknown {
	return {
		id: entityId,
		triples: [{ subject: entityId, predicate, object: value }],
		...overrides
	};
}

function failure(code: ClockProjectionError) {
	return { ok: false, error: { code } } as const;
}

describe('projectClockFact', () => {
	it('returns not_configured without inspecting the raw entity', () => {
		const unreadable = new Proxy(
			{},
			{
				get() {
					throw new Error('raw entity was inspected');
				}
			}
		);

		expect(projectClockFact({ state: 'not_configured' }, scope, unreadable)).toEqual({
			ok: true,
			value: { state: 'not_configured' }
		});
	});

	it('copies configured display metadata and the current finite numeric fact', () => {
		expect(projectClockFact(configured, scope, rawClock())).toEqual({
			ok: true,
			value: {
				state: 'configured',
				label: 'Village time',
				value: 317,
				unit: 'minute'
			}
		});
		expect(projectClockFact(configured, scope, rawClock(318))).toMatchObject({
			ok: true,
			value: { value: 318 }
		});
	});

	it.each([undefined, null])('classifies a %s returned entity as missing', (raw) => {
		expect(projectClockFact(configured, scope, raw)).toEqual(failure('clock_missing'));
	});

	it('classifies zero matching facts as missing', () => {
		expect(
			projectClockFact(configured, scope, {
				id: entityId,
				triples: [{ subject: entityId, predicate: 'campaign.clock.previous', object: 316 }]
			})
		).toEqual(failure('clock_missing'));
	});

	it('classifies multiple matching facts as ambiguous even when values are equal', () => {
		for (const values of [
			[317, 318],
			[317, 317]
		]) {
			expect(
				projectClockFact(configured, scope, {
					id: entityId,
					triples: values.map((object) => ({ subject: entityId, predicate, object }))
				})
			).toEqual(failure('clock_ambiguous'));
		}
	});

	// spec: campaign-clock-projection / Clock projection has configured and not-configured states
	it('counts matching facts before applying clock-specific value validation', () => {
		expect(
			projectClockFact(configured, scope, {
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{ subject: entityId, predicate, object: 'late' }
				]
			})
		).toEqual(failure('clock_ambiguous'));
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('allows valid three-key literal, known-reference, and unknown triples beside one clock fact', () => {
		expect(
			projectClockFact(configured, scope, {
				id: entityId,
				triples: [
					{
						subject: entityId,
						predicate: 'world.entity.name',
						object: 'other.semmachina.foreign.world.location.fake'
					},
					{
						subject: entityId,
						predicate: 'world.location.current',
						object: `${scope.locationPrefix}.green`
					},
					{
						subject: entityId,
						predicate: 'case.solution.method',
						object: `${scope.basePrefix}.world.item.poison`
					},
					{ subject: entityId, predicate: 'campaign.clock.running', object: true },
					{ subject: entityId, predicate: 'campaign.clock.previous', object: 316 },
					{ subject: entityId, predicate, object: 317 }
				]
			})
		).toEqual({
			ok: true,
			value: { state: 'configured', label: 'Village time', value: 317, unit: 'minute' }
		});
	});

	it.each([
		['primitive entity', 'bad'],
		['missing triples', { id: entityId }],
		['non-array triples', { id: entityId, triples: {} }],
		['primitive triple', { id: entityId, triples: [3] }],
		['non-string subject', rawClock(317, { triples: [{ subject: 4, predicate, object: 317 }] })],
		[
			'mismatched in-scope subject',
			rawClock(317, {
				triples: [{ subject: `${scope.basePrefix}.engine.campaign.other`, predicate, object: 317 }]
			})
		],
		[
			'non-canonical predicate',
			rawClock(317, { triples: [{ subject: entityId, predicate: 'clock', object: 317 }] })
		],
		[
			'non-string predicate',
			rawClock(317, { triples: [{ subject: entityId, predicate: 4, object: 317 }] })
		],
		['string value', rawClock('317')],
		['boolean value', rawClock(true)],
		['NaN value', rawClock(Number.NaN)],
		['infinite value', rawClock(Number.POSITIVE_INFINITY)],
		[
			'typed number',
			rawClock(317, {
				triples: [{ subject: entityId, predicate, object: 317, datatype: 'xsd:double' }]
			})
		],
		[
			'non-string datatype',
			rawClock(317, { triples: [{ subject: entityId, predicate, object: 317, datatype: null }] })
		]
	])('classifies a malformed %s as malformed', (_name, raw) => {
		expect(projectClockFact(configured, scope, raw)).toEqual(failure('clock_malformed'));
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['datatype', 'xsd:string'],
		['source', 'author'],
		['timestamp', '2026-08-03T12:00:00Z'],
		['context', 'campaign'],
		['confidence', 0.75]
	])('rejects extra triple key %s=%s', (field, value) => {
		expect(
			projectClockFact(configured, scope, {
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{
						subject: entityId,
						predicate: 'campaign.clock.note',
						object: 'note',
						[field]: value
					}
				]
			})
		).toEqual(failure('clock_malformed'));
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['nonfinite number', { predicate: 'campaign.clock.note', object: Number.NEGATIVE_INFINITY }],
		['null object', { predicate: 'campaign.clock.note', object: null }],
		['object literal', { predicate: 'campaign.clock.note', object: { nested: true } }],
		['non-entity location reference', { predicate: 'world.location.current', object: 'not-an-id' }],
		['non-entity case reference', { predicate: 'case.solution.method', object: 42 }],
		['boolean world.entity.name', { predicate: 'world.entity.name', object: true }],
		['numeric world.entity.description', { predicate: 'world.entity.description', object: 7 }],
		['out-of-range geo.location.latitude', { predicate: 'geo.location.latitude', object: 120 }],
		['out-of-range geo.location.longitude', { predicate: 'geo.location.longitude', object: -181 }],
		['string numeric attribute', { predicate: 'character.attribute.health', object: 'full' }],
		['string boolean flag', { predicate: 'turn.verdict.requires-roll', object: 'yes' }]
	])('rejects malformed unrelated value: %s', (_name, fields) => {
		expect(
			projectClockFact(configured, scope, {
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{
						subject: entityId,
						...fields
					}
				]
			})
		).toEqual(failure('clock_malformed'));
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['configured entity', { ...configured, entityId: 'not-an-entity' }, rawClock()],
		['returned entity', configured, rawClock(317, { id: 'not-an-entity' })],
		[
			'fact subject',
			configured,
			rawClock(317, { triples: [{ subject: 'not-an-entity', predicate, object: 317 }] })
		],
		[
			'known entity reference object',
			configured,
			{
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{
						subject: entityId,
						predicate: 'world.location.current',
						object: 'not-an-entity'
					}
				]
			}
		]
	] as const)(
		'classifies malformed canonical syntax in the %s as malformed',
		(_name, config, raw) => {
			expect(projectClockFact(config as ClockConfig, scope, raw)).toEqual(
				failure('clock_malformed')
			);
		}
	);

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		[
			'configured entity',
			{ ...configured, entityId: 'c360.semmachina.world10.village.campaign.clock' },
			rawClock()
		],
		[
			'returned entity',
			configured,
			rawClock(317, { id: 'c360.semmachina.world10.engine.campaign.clock' })
		],
		[
			'mismatched returned entity',
			configured,
			rawClock(317, { id: `${scope.basePrefix}.engine.campaign.other` })
		],
		[
			'fact subject',
			configured,
			rawClock(317, {
				triples: [
					{
						subject: 'c360.semmachina.world10.engine.campaign.clock',
						predicate,
						object: 317
					}
				]
			})
		],
		[
			'out-of-world world.location.current on character clock read',
			configured,
			{
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{
						subject: entityId,
						predicate: 'world.location.current',
						object: 'c360.semmachina.world10.world.location.green'
					}
				]
			}
		],
		[
			'non-location entity in world.location.current',
			configured,
			{
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{
						subject: entityId,
						predicate: 'world.location.current',
						object: `${scope.basePrefix}.world.character.rowan`
					}
				]
			}
		],
		[
			'out-of-world case.solution.method on case clock read',
			configured,
			{
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{
						subject: entityId,
						predicate: 'case.solution.method',
						object: 'c360.semmachina.world10.world.item.poison'
					}
				]
			}
		],
		[
			'out-of-world case.solution.motive on case clock read',
			configured,
			{
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{
						subject: entityId,
						predicate: 'case.solution.motive',
						object: 'c360.semmachina.world10.mystery.evidence.ledger'
					}
				]
			}
		]
	] as const)('classifies an out-of-scope %s without prefix confusion', (_name, config, raw) => {
		expect(projectClockFact(config as ClockConfig, scope, raw)).toEqual(
			failure('clock_out_of_scope')
		);
	});

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it.each(['nudge', 'connect', 'next-step'] as const)(
		'accepts valid closed companion.bond.hint-level value %s alongside a valid clock',
		(hintLevel) => {
			expect(
				projectClockFact(configured, scope, {
					id: entityId,
					triples: [
						{ subject: entityId, predicate, object: 317 },
						{ subject: entityId, predicate: 'companion.bond.hint-level', object: hintLevel }
					]
				})
			).toEqual({
				ok: true,
				value: {
					state: 'configured',
					label: 'Village time',
					value: 317,
					unit: 'minute'
				}
			});
		}
	);

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it.each([
		['numeric companion.bond.hint-level', 'companion.bond.hint-level', 2],
		['unknown companion.bond.hint-level', 'companion.bond.hint-level', 'reveal-the-culprit'],
		['negative case.requirement.suspects', 'case.requirement.suspects', -1],
		['zero case.requirement.suspects', 'case.requirement.suspects', 0],
		['fractional case.requirement.suspects', 'case.requirement.suspects', 1.5],
		['zero case.requirement.evidence', 'case.requirement.evidence', 0],
		['negative case.timeline.order', 'case.timeline.order', -2],
		['fractional case.timeline.order', 'case.timeline.order', 2.5],
		[
			'trailing-hyphen predicate',
			'world.relation.knows-',
			`${scope.basePrefix}.world.character.ada`
		]
	] as const)(
		'classifies %s alongside a valid clock as clock_malformed',
		(_name, siblingPredicate, siblingObject) => {
			expect(
				projectClockFact(configured, scope, {
					id: entityId,
					triples: [
						{ subject: entityId, predicate, object: 317 },
						{ subject: entityId, predicate: siblingPredicate, object: siblingObject }
					]
				})
			).toEqual(failure('clock_malformed'));
		}
	);

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it('accepts positive whole-number ordinal predicates alongside a valid clock', () => {
		expect(
			projectClockFact(configured, scope, {
				id: entityId,
				triples: [
					{ subject: entityId, predicate, object: 317 },
					{ subject: entityId, predicate: 'case.requirement.suspects', object: 2 },
					{ subject: entityId, predicate: 'case.requirement.evidence', object: 1 },
					{ subject: entityId, predicate: 'case.timeline.order', object: 3 },
					{ subject: entityId, predicate: 'turn.resume.attempts', object: 1 }
				]
			})
		).toEqual({
			ok: true,
			value: {
				state: 'configured',
				label: 'Village time',
				value: 317,
				unit: 'minute'
			}
		});
	});

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it.each([-1, 0] as const)(
		'classifies turn.resume.attempts=%d as clock_malformed both as clock and sibling',
		(attempts) => {
			const attemptsClock: ClockConfig = {
				...configured,
				predicate: 'turn.resume.attempts'
			};
			expect(
				projectClockFact(attemptsClock, scope, {
					id: entityId,
					triples: [{ subject: entityId, predicate: 'turn.resume.attempts', object: attempts }]
				})
			).toEqual(failure('clock_malformed'));
			expect(
				projectClockFact(configured, scope, {
					id: entityId,
					triples: [
						{ subject: entityId, predicate, object: 317 },
						{ subject: entityId, predicate: 'turn.resume.attempts', object: attempts }
					]
				})
			).toEqual(failure('clock_malformed'));
		}
	);

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it('accepts turn.resume.attempts=1 as configured clock fact', () => {
		const attemptsClock: ClockConfig = {
			...configured,
			predicate: 'turn.resume.attempts'
		};
		expect(
			projectClockFact(attemptsClock, scope, {
				id: entityId,
				triples: [{ subject: entityId, predicate: 'turn.resume.attempts', object: 1 }]
			})
		).toEqual({
			ok: true,
			value: {
				state: 'configured',
				label: 'Village time',
				value: 1,
				unit: 'minute'
			}
		});
	});

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it.each([
		['empty world.entity.name', 'world.entity.name', ''],
		['513-byte ASCII world.entity.name', 'world.entity.name', 'a'.repeat(513)],
		['513-byte multibyte world.entity.name', 'world.entity.name', '€'.repeat(171)],
		['empty world.entity.description', 'world.entity.description', ''],
		['513-byte ASCII world.entity.description', 'world.entity.description', 'a'.repeat(513)],
		['513-byte multibyte world.entity.description', 'world.entity.description', '€'.repeat(171)]
	] as const)(
		'classifies %s alongside a valid clock as clock_malformed',
		(_label, textPredicate, textValue) => {
			expect(
				projectClockFact(configured, scope, {
					id: entityId,
					triples: [
						{ subject: entityId, predicate, object: 317 },
						{ subject: entityId, predicate: textPredicate, object: textValue }
					]
				})
			).toEqual(failure('clock_malformed'));
		}
	);

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it.each([
		['512-byte ASCII', 'a'.repeat(512)],
		['510-byte multibyte UTF-8', '€'.repeat(170)],
		['6-part-ID-shaped display text', `${scope.basePrefix}.world.location.square`]
	] as const)(
		'accepts %s for world.entity.name and world.entity.description alongside a valid clock',
		(_label, textValue) => {
			expect(
				projectClockFact(configured, scope, {
					id: entityId,
					triples: [
						{ subject: entityId, predicate, object: 317 },
						{ subject: entityId, predicate: 'world.entity.name', object: textValue },
						{ subject: entityId, predicate: 'world.entity.description', object: textValue }
					]
				})
			).toEqual({
				ok: true,
				value: {
					state: 'configured',
					label: 'Village time',
					value: 317,
					unit: 'minute'
				}
			});
		}
	);

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it.each([
		['world.entity.kind', 'character', 'not-a-kind'],
		['character.status.current', 'healthy', 'not-a-status'],
		['evidence.truth.status', 'clue', 'not-a-truth-status'],
		['evidence.reveal.phase', 'investigation', 'not-a-phase'],
		['evidence.reveal.kind', 'observe', 'not-a-reveal-kind'],
		['belief.stance.current', 'affirms', 'not-a-stance'],
		['companion.candidate.policy', 'reactive', 'not-a-policy'],
		['companion.bond.policy', 'bounded-initiative', 'not-a-policy'],
		['companion.bond.hint-level', 'nudge', 'not-a-hint-level'],
		['case.lifecycle.phase', 'cold_open', 'not-a-phase'],
		['case.lifecycle.from-phase', 'discovery', 'not-a-phase'],
		['case.lifecycle.to-phase', 'accusation', 'not-a-phase'],
		['case.transition.from', 'denouement', 'not-a-phase'],
		['case.lifecycle.event-kind', 'body-observed', 'not-an-event-kind'],
		['turn.phase.current', 'accepted', 'not-a-turn-phase'],
		['turn.case-decision.kind', 'question', 'not-a-decision-kind'],
		['turn.companion.trigger-kind', 'player-hint', 'not-a-trigger-kind'],
		['turn.companion.trigger-source', 'case-decision', 'not-a-trigger-source'],
		['turn.verdict.plausibility', 'plausible', 'not-a-plausibility'],
		['turn.verdict.risk', 'moderate', 'not-a-risk'],
		['turn.verdict.consequence', 'complication', 'not-a-consequence'],
		['turn.roll.band', 'partial', 'not-a-band'],
		['turn.failure.reason', 'effect-invalid', 'not-a-failure-reason']
	] as const)(
		'accepts registered and rejects unregistered closed-vocabulary %s alongside a valid health clock',
		(closedPredicate, validValue, invalidValue) => {
			const characterId = `${scope.basePrefix}.world.character.ada`;
			const healthClock: ClockConfig = {
				state: 'configured',
				entityId: characterId,
				predicate: 'character.attribute.health',
				label: 'Health',
				unit: 'hp',
				valueType: 'number'
			};
			expect(
				projectClockFact(healthClock, scope, {
					id: characterId,
					triples: [
						{ subject: characterId, predicate: 'character.attribute.health', object: 3 },
						{ subject: characterId, predicate: closedPredicate, object: validValue }
					]
				})
			).toEqual({
				ok: true,
				value: {
					state: 'configured',
					label: 'Health',
					value: 3,
					unit: 'hp'
				}
			});
			expect(
				projectClockFact(healthClock, scope, {
					id: characterId,
					triples: [
						{ subject: characterId, predicate: 'character.attribute.health', object: 3 },
						{ subject: characterId, predicate: closedPredicate, object: invalidValue }
					]
				})
			).toEqual(failure('clock_malformed'));
		}
	);

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it.each(['rule', 'operator', 'component', 'framework'] as const)(
		'accepts registered case.transition.source %s alongside a valid suspects clock',
		(source) => {
			const caseId = `${scope.basePrefix}.mystery.case.main`;
			const suspectsClock: ClockConfig = {
				state: 'configured',
				entityId: caseId,
				predicate: 'case.requirement.suspects',
				label: 'Suspects',
				unit: 'suspect',
				valueType: 'number'
			};
			expect(
				projectClockFact(suspectsClock, scope, {
					id: caseId,
					triples: [
						{ subject: caseId, predicate: 'case.requirement.suspects', object: 3 },
						{ subject: caseId, predicate: 'case.transition.source', object: source }
					]
				})
			).toEqual({
				ok: true,
				value: {
					state: 'configured',
					label: 'Suspects',
					value: 3,
					unit: 'suspect'
				}
			});
		}
	);

	// spec: campaign-clock-projection / Clock projection fails closed on missing, ambiguous, malformed, or out-of-scope facts
	it('classifies unregistered case.transition.source alongside a valid suspects clock as clock_malformed', () => {
		const caseId = `${scope.basePrefix}.mystery.case.main`;
		const suspectsClock: ClockConfig = {
			state: 'configured',
			entityId: caseId,
			predicate: 'case.requirement.suspects',
			label: 'Suspects',
			unit: 'suspect',
			valueType: 'number'
		};
		expect(
			projectClockFact(suspectsClock, scope, {
				id: caseId,
				triples: [
					{ subject: caseId, predicate: 'case.requirement.suspects', object: 3 },
					{ subject: caseId, predicate: 'case.transition.source', object: 'unregistered' }
				]
			})
		).toEqual(failure('clock_malformed'));
	});

	it('does not depend on wall time or mutate its inputs', () => {
		vi.useFakeTimers();
		try {
			const raw = rawClock(317) as {
				id: string;
				triples: Array<Record<string, unknown>>;
			};
			const before = structuredClone(raw);
			vi.setSystemTime(new Date('2000-01-01T00:00:00Z'));
			const first = projectClockFact(configured, scope, raw);
			vi.setSystemTime(new Date('2099-12-31T23:59:59Z'));
			const second = projectClockFact(configured, scope, raw);

			expect(second).toEqual(first);
			expect(raw).toEqual(before);
		} finally {
			vi.useRealTimers();
		}
	});
});
