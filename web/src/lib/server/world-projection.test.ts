import { describe, expect, it, vi } from 'vitest';

import { loadDeploymentConfig } from './deployment-config';
import { issueProjectionPrincipal } from './projection-principal';
import {
	ENTITY_QUERY,
	LOCATIONS_QUERY,
	PATH_SEARCH_QUERY,
	MAX_GRAPHQL_RESPONSE_BYTES,
	MAX_NEIGHBORS_PER_PLACE,
	MAX_PATH_SEARCH_NODES,
	createWorldProjectionAdapter
} from './world-projection';
import { assembleWorldProjectionRoute, createWorldProjectionRoute } from './world-projection-route';

const LOCATION_A = 'c360.semmachina.bellweather.world.location.green';
const LOCATION_B = 'c360.semmachina.bellweather.world.location.maze';
const FOREIGN_LOCATION = 'other.semmachina.bellweather.world.location.road';
const CLOCK_ID = 'c360.semmachina.bellweather.engine.campaign.main';

interface RawTriple {
	subject: string;
	predicate: string;
	object: unknown;
	datatype?: string;
	source?: string;
}

const environment = {
	SEMMACHINA_GRAPHQL_URL: 'http://127.0.0.1:8080/graphql',
	SEMMACHINA_GRAPHQL_POSTURE: 'loopback',
	SEMMACHINA_WORLD_ORG: 'c360',
	SEMMACHINA_WORLD_PLATFORM: 'semmachina',
	SEMMACHINA_WORLD_NAMESPACE: 'bellweather',
	SEMMACHINA_WORLD_TEMPLATE: 'bellweather-maze'
};

function entity(id: string, name = 'A place') {
	return {
		id,
		triples: [
			{ subject: id, predicate: 'world.entity.kind', object: 'location' },
			{ subject: id, predicate: 'world.entity.name', object: name }
		] as RawTriple[],
		storage_ref: { bucket: 'must-not-leak' },
		message_type: { domain: 'private' },
		version: 42,
		updated_at: '2026-08-03T00:00:00Z'
	};
}

function entityPage(entities: unknown[], next_cursor: string | null = null) {
	return { entities, next_cursor };
}

function pathSearchResult(
	startId: string,
	edges: ReadonlyArray<{ from: string; to: string; predicate: string }> = [],
	truncated = false
) {
	return {
		entities: [{ id: startId, depth: 0 }, ...edges.map((edge) => ({ id: edge.to, depth: 1 }))],
		paths: [[], ...edges.map((edge) => [edge])],
		truncated
	};
}

function exactEntity(value: unknown, kvRevision = 1) {
	return { entity: value, kvRevision };
}

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'content-type': 'application/json' }
	});
}

function queuedFetch(responses: Response[]) {
	return vi.fn<typeof fetch>(async () => {
		const response = responses.shift();
		if (response === undefined) throw new Error('unexpected upstream request');
		return response;
	});
}

describe('world projection route', () => {
	it.each([
		'?prefix=other.world',
		'?entityId=' + encodeURIComponent(LOCATION_A),
		'?credentials=secret',
		'?query=%7Bentities%7D',
		'?graphql=%7Bentity%7D',
		'?clockEntityId=' + encodeURIComponent(CLOCK_ID)
	])('refuses browser authority %s before calling upstream', async (suffix) => {
		const projectWorld = vi.fn(async () => ({
			places: [],
			clock: { state: 'not_configured' as const }
		}));
		const route = createWorldProjectionRoute({
			projectWorld,
			authorize: async () => ({}) as never
		});
		const response = await route(new Request(`https://surface.test/api/world${suffix}`));
		expect(response.status).toBe(400);
		expect(projectWorld).not.toHaveBeenCalled();
	});

	it('refuses a browser Authorization header before calling upstream', async () => {
		const projectWorld = vi.fn(async () => ({
			places: [],
			clock: { state: 'not_configured' as const }
		}));
		const route = createWorldProjectionRoute({
			projectWorld,
			authorize: async () => ({}) as never
		});
		const response = await route(
			new Request('https://surface.test/api/world', {
				headers: { authorization: 'Bearer browser-secret' }
			})
		);
		expect(response.status).toBe(400);
		expect(projectWorld).not.toHaveBeenCalled();
	});

	it('returns only the closed projection from a parameterless GET', async () => {
		const config = loadDeploymentConfig(environment);
		const principal = issueProjectionPrincipal(config);
		const projectWorld = vi.fn(async () => ({
			places: [{ id: LOCATION_A, label: 'Green', connections: [] }],
			clock: { state: 'not_configured' as const }
		}));
		const response = await createWorldProjectionRoute({
			projectWorld,
			authorize: async () => principal
		})(new Request('https://surface.test/api/world'));
		expect(response.status).toBe(200);
		expect(await response.json()).toEqual({
			places: [{ id: LOCATION_A, label: 'Green', connections: [] }],
			clock: { state: 'not_configured' }
		});
	});

	it('denies by default without an authenticated principal and never invokes the adapter', async () => {
		const projectWorld = vi.fn();
		const response = await createWorldProjectionRoute({ projectWorld })(
			new Request('https://surface.test/api/world')
		);
		expect(response.status).toBe(401);
		expect(projectWorld).not.toHaveBeenCalled();
	});

	it('redacts unexpected upstream and credential detail from route failures', async () => {
		const config = loadDeploymentConfig(environment);
		const projectWorld = vi.fn(async () => {
			throw new Error('Bearer upstream-secret at graph.internal');
		});
		const response = await createWorldProjectionRoute({
			projectWorld,
			authorize: async () => issueProjectionPrincipal(config)
		})(new Request('https://surface.test/api/world'));
		const body = await response.text();
		expect(response.status).toBe(500);
		expect(body).toContain('projection_failed');
		expect(body).not.toContain('upstream-secret');
		expect(body).not.toContain('graph.internal');
	});

	it('returns a retryable service status for index_not_ready without leaking upstream detail', async () => {
		const config = loadDeploymentConfig(environment);
		const projectWorld = vi.fn(async () => {
			const error = new Error('index_not_ready') as Error & { code: string; name: string };
			error.name = 'ProjectionError';
			error.code = 'index_not_ready';
			throw error;
		});
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([jsonResponse({ errors: [{ extensions: { code: 'index_not_ready' } }] })])
		);
		const response = await createWorldProjectionRoute({
			projectWorld: (principal) => adapter.projectWorld(principal),
			authorize: async () => issueProjectionPrincipal(config)
		})(new Request('https://surface.test/api/world'));
		expect(projectWorld).not.toHaveBeenCalled();
		expect(response.status).toBe(503);
		expect(await response.json()).toEqual({ error: { code: 'index_not_ready' } });
	});

	// spec: world-graph-projection / Transient index readiness has an accessible explicit retry
	it('returns retryable 503 on SemEngine graph-gateway pathSearch index_not_ready and recovers on retry', async () => {
		const route = assembleWorldProjectionRoute({
			environment,
			fetcher: queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A, 'Green')]) } }),
				jsonResponse({
					data: { pathSearch: null },
					errors: [
						{
							message: 'index warming up',
							path: ['pathSearch'],
							extensions: { class: 'transient', code: 'index_not_ready' }
						}
					]
				}),
				jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A, 'Green')]) } }),
				jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A) } })
			]),
			authorize: async (_request, config) => issueProjectionPrincipal(config)
		});

		const warmup = await route(new Request('https://surface.test/api/world'));
		expect(warmup.status).toBe(503);
		expect(await warmup.json()).toEqual({ error: { code: 'index_not_ready' } });

		const recovered = await route(new Request('https://surface.test/api/world'));
		expect(recovered.status).toBe(200);
		expect(await recovered.json()).toEqual({
			places: [{ id: LOCATION_A, label: 'Green', connections: [] }],
			clock: { state: 'not_configured' }
		});
	});

	// spec: world-graph-projection / Transient index readiness has an accessible explicit retry
	it.each([
		{
			name: 'permanent invalid_request refusal',
			response: jsonResponse({
				data: { pathSearch: null },
				errors: [
					{
						message: 'invalid pathSearch argument canary',
						path: ['pathSearch'],
						extensions: { class: 'invalid', code: 'invalid_request' }
					}
				]
			}),
			expectedCode: 'invalid_upstream'
		},
		{
			name: 'permanent entity_not_found refusal',
			response: jsonResponse({
				data: { pathSearch: null },
				errors: [
					{
						message: 'entity not found canary',
						path: ['pathSearch'],
						extensions: { class: 'invalid', code: 'entity_not_found' }
					}
				]
			}),
			expectedCode: 'invalid_upstream'
		},
		{
			name: 'gateway internal refusal',
			response: jsonResponse({
				data: { pathSearch: null },
				errors: [
					{
						message: 'request to graph.query.pathSearch failed',
						path: ['pathSearch'],
						extensions: { class: 'transient', code: 'internal' }
					}
				]
			}),
			expectedCode: 'invalid_upstream'
		},
		{
			name: 'gateway unclassified fatal refusal without code',
			response: jsonResponse({
				data: { pathSearch: null },
				errors: [
					{
						message: 'request to graph.query.pathSearch failed',
						path: ['pathSearch'],
						extensions: { class: 'fatal' }
					}
				]
			}),
			expectedCode: 'invalid_upstream'
		},
		{
			name: 'non-transient class paired with index_not_ready code',
			response: jsonResponse({
				data: { pathSearch: null },
				errors: [
					{
						message: 'misclassified permanent failure canary',
						path: ['pathSearch'],
						extensions: { class: 'invalid', code: 'index_not_ready' }
					}
				]
			}),
			expectedCode: 'invalid_upstream'
		},
		{
			name: 'mixed index_not_ready and permanent error',
			response: jsonResponse({
				data: { pathSearch: null },
				errors: [
					{
						message: 'index warming up',
						path: ['pathSearch'],
						extensions: { class: 'transient', code: 'index_not_ready' }
					},
					{
						message: 'permanent error canary',
						path: ['pathSearch'],
						extensions: { class: 'invalid', code: 'invalid_request' }
					}
				]
			}),
			expectedCode: 'invalid_upstream'
		},
		{
			name: 'gateway HTTP 500 no-responder failure',
			response: jsonResponse(
				{
					data: { pathSearch: null },
					errors: [
						{
							message: 'request to graph.query.pathSearch: no responders',
							path: ['pathSearch'],
							extensions: { class: 'transient', code: 'internal' }
						}
					]
				},
				500
			),
			expectedCode: 'upstream_unavailable'
		},
		{
			name: 'gateway HTTP 504 timeout failure',
			response: jsonResponse(
				{
					data: { pathSearch: null },
					errors: [
						{
							message: 'request timeout',
							path: ['pathSearch'],
							extensions: { class: 'transient', code: 'internal' }
						}
					]
				},
				504
			),
			expectedCode: 'upstream_unavailable'
		}
	])('keeps $name non-retryable HTTP 502 without leaking detail', async (testCase) => {
		const route = assembleWorldProjectionRoute({
			environment,
			fetcher: queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A, 'Green')]) } }),
				testCase.response
			]),
			authorize: async (_request, config) => issueProjectionPrincipal(config)
		});

		const response = await route(new Request('https://surface.test/api/world'));
		const text = await response.text();
		expect(response.status).toBe(502);
		expect(JSON.parse(text)).toEqual({ error: { code: testCase.expectedCode } });
		expect(text).not.toContain('canary');
		expect(text).not.toContain('graph.query.pathSearch');
	});

	it('validates deployment configuration eagerly while retaining default-deny assembly', async () => {
		const fetcher = vi.fn<typeof fetch>();
		expect(() =>
			assembleWorldProjectionRoute({
				environment: { ...environment, SEMMACHINA_GRAPHQL_URL: '' },
				fetcher
			})
		).toThrow();
		const route = assembleWorldProjectionRoute({ environment, fetcher });
		expect((await route(new Request('https://surface.test/api/world'))).status).toBe(401);
		expect(fetcher).not.toHaveBeenCalled();
	});

	it('assembles one immutable config and adapter for every request', async () => {
		const identities: object[] = [];
		const fetcher = queuedFetch([
			jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
			jsonResponse({ data: { entitiesByPrefix: entityPage([]) } })
		]);
		const route = assembleWorldProjectionRoute({
			environment,
			fetcher,
			authorize: async (_request, config) => {
				identities.push(config.deploymentInstance);
				return issueProjectionPrincipal(config);
			}
		});
		expect((await route(new Request('https://surface.test/api/world'))).status).toBe(200);
		expect((await route(new Request('https://surface.test/api/world'))).status).toBe(200);
		expect(identities).toHaveLength(2);
		expect(identities[0]).toBe(identities[1]);
		expect(fetcher).toHaveBeenCalledTimes(2);
	});

	it('redacts the server proxy token when an authenticated upstream request fails', async () => {
		const token = 'server-only-proxy-token';
		const route = assembleWorldProjectionRoute({
			environment: {
				...environment,
				SEMMACHINA_GRAPHQL_URL: 'https://graph.example.test/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: 'auth_proxy',
				SEMMACHINA_GRAPHQL_AUTH_TOKEN: token
			},
			fetcher: vi.fn(async () => {
				throw new Error(`proxy refused ${token}`);
			}),
			authorize: async (_request, config) => issueProjectionPrincipal(config)
		});
		const response = await route(new Request('https://surface.test/api/world'));
		const body = await response.text();
		expect(response.status).toBe(502);
		expect(body).toContain('upstream_unavailable');
		expect(body).not.toContain(token);
	});
});

describe('fixed SemEngine GraphQL adapter', () => {
	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('traverses every EntityPage and forwards opaque cursors', async () => {
		const config = loadDeploymentConfig(environment);
		const fetcher = queuedFetch([
			jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A)], 'opaque-2') } }),
			jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_B)]) } }),
			jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A) } }),
			jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_B) } })
		]);

		await expect(
			createWorldProjectionAdapter(config, fetcher).projectWorld(issueProjectionPrincipal(config))
		).resolves.toMatchObject({ places: [{ id: LOCATION_A }, { id: LOCATION_B }] });
		const prefixBodies = fetcher.mock.calls
			.slice(0, 2)
			.map((call) => JSON.parse(String(call[1]?.body)));
		expect(prefixBodies.map((body) => body.variables.cursor)).toEqual([null, 'opaque-2']);
	});

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it.each([
		['omitted next_cursor on isolated location', [{ entities: [entity(LOCATION_A)] }]],
		[
			'empty string next_cursor on isolated location',
			[{ entities: [entity(LOCATION_A)], next_cursor: '' }]
		],
		[
			'omitted next_cursor on later page',
			[entityPage([entity(LOCATION_A)], 'opaque-2'), { entities: [entity(LOCATION_B)] }]
		]
	])('rejects EntityPage with %s as invalid_upstream', async (_name, pages) => {
		const config = loadDeploymentConfig(environment);
		const fetcher = queuedFetch([
			...pages.map((page) => jsonResponse({ data: { entitiesByPrefix: page } })),
			jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A) } }),
			jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_B) } })
		]);
		const adapter = createWorldProjectionAdapter(config, fetcher);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			name: 'ProjectionError',
			code: 'invalid_upstream'
		});
		expect(fetcher).toHaveBeenCalledTimes(pages.length);
	});

	it.each([
		[
			'repeated cursor',
			entityPage([entity(LOCATION_A)], 'again'),
			entityPage([entity(LOCATION_B)], 'again')
		],
		[
			'malformed later page',
			entityPage([entity(LOCATION_A)], 'next'),
			{ entities: [], next_cursor: 7 }
		],
		[
			'later-page scope violation',
			entityPage([entity(LOCATION_A)], 'next'),
			entityPage([entity(FOREIGN_LOCATION)])
		]
	])('fails the whole projection for %s', async (_name, first, second) => {
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: first } }),
				jsonResponse({ data: { entitiesByPrefix: second } })
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			name: 'ProjectionError'
		});
	});

	it('requires the beta.160 ExactEntity envelope for a configured clock', async () => {
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_CLOCK_ENTITY_ID: CLOCK_ID,
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
				jsonResponse({ data: { entity: { id: CLOCK_ID, triples: [] } } })
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'invalid_clock'
		});
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('rejects beta.159 relationship aliases even alongside canonical fields', async () => {
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A)]) } }),
				jsonResponse({
					data: {
						pathSearch: {
							entities: [
								{ id: LOCATION_A, depth: 0 },
								{ id: CLOCK_ID, depth: 1 }
							],
							paths: [
								[],
								[
									{
										from: LOCATION_A,
										to: CLOCK_ID,
										predicate: 'world.entity.belongs-to',
										from_entity_id: LOCATION_A,
										to_entity_id: CLOCK_ID,
										edge_type: 'world.entity.belongs-to'
									}
								]
							],
							truncated: false
						}
					}
				})
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'invalid_upstream'
		});
	});

	it('classifies beta.160 index_not_ready errors as explicitly retryable', async () => {
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({
					errors: [{ message: 'not ready', extensions: { code: 'index_not_ready' } }]
				})
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'index_not_ready'
		});
	});

	it('rejects a continuation chain beyond the configured page cap', async () => {
		const config = loadDeploymentConfig(environment);
		const responses = Array.from({ length: config.graphql.placePageLimit }, (_, index) =>
			jsonResponse({
				data: {
					entitiesByPrefix: entityPage(
						[entity(`c360.semmachina.bellweather.world.location.page-${index}`)],
						`cursor-${index + 1}`
					)
				}
			})
		);
		await expect(
			createWorldProjectionAdapter(config, queuedFetch(responses)).projectWorld(
				issueProjectionPrincipal(config)
			)
		).rejects.toMatchObject({ code: 'projection_capacity_exceeded' });
	});

	it('rejects the aggregate entity cap across otherwise valid pages', async () => {
		const config = loadDeploymentConfig(environment);
		const responses = Array.from({ length: 5 }, (_, pageIndex) =>
			jsonResponse({
				data: {
					entitiesByPrefix: entityPage(
						Array.from({ length: 200 }, (_, entityIndex) =>
							entity(`c360.semmachina.bellweather.world.location.cap-${pageIndex}-${entityIndex}`)
						),
						pageIndex === 4 ? null : `aggregate-${pageIndex + 1}`
					)
				}
			})
		);
		await expect(
			createWorldProjectionAdapter(config, queuedFetch(responses)).projectWorld(
				issueProjectionPrincipal(config)
			)
		).rejects.toMatchObject({ code: 'projection_capacity_exceeded' });
	});
	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('accepts identifier-shaped display names and strips unknown three-key triples', async () => {
		const config = loadDeploymentConfig(environment);
		const candidate = entity(LOCATION_A, 'other.semmachina.foreign.world.location.fake');
		candidate.triples.push(
			{
				subject: LOCATION_A,
				predicate: 'entity.indexing.profile',
				object: 'content'
			},
			{
				subject: LOCATION_A,
				predicate: 'core.identity.referenced-by',
				object: 'c360.semmachina.bellweather.world.scene.green'
			}
		);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([candidate]) } }),
				jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A) } })
			])
		);

		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).resolves.toEqual({
			places: [
				{ id: LOCATION_A, label: 'other.semmachina.foreign.world.location.fake', connections: [] }
			],
			clock: { state: 'not_configured' }
		});
	});

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('uses only fixed documents, server-derived variables, and no browser credentials', async () => {
		const config = loadDeploymentConfig(environment);
		const principal = issueProjectionPrincipal(config);
		const fetcher = queuedFetch([
			jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A, 'Green')]) } }),
			jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A) } })
		]);
		const adapter = createWorldProjectionAdapter(config, fetcher);
		await adapter.projectWorld(principal);
		expect(fetcher).toHaveBeenCalledTimes(2);
		const requests = fetcher.mock.calls.map((call) => JSON.parse(String(call[1]?.body)));
		expect(requests).toEqual([
			{
				query: LOCATIONS_QUERY,
				variables: {
					prefix: 'c360.semmachina.bellweather.world.location',
					limit: 200,
					cursor: null
				}
			},
			{
				query: PATH_SEARCH_QUERY,
				variables: {
					startEntity: LOCATION_A,
					direction: 'outgoing',
					maxDepth: 1,
					maxNodes: MAX_PATH_SEARCH_NODES
				}
			}
		]);
		for (const call of fetcher.mock.calls) {
			const headers = new Headers(call[1]?.headers);
			expect(headers.get('authorization')).toBeNull();
			expect(call[1]?.redirect).toBe('error');
		}
	});

	it('requires a genuine in-scope authenticated principal before any upstream dial', async () => {
		const config = loadDeploymentConfig(environment);
		const fetcher = vi.fn<typeof fetch>();
		const adapter = createWorldProjectionAdapter(config, fetcher);
		await expect(
			adapter.projectWorld({ scopeKey: config.scope.basePrefix } as never)
		).rejects.toMatchObject({
			code: 'unauthorized'
		});
		expect(fetcher).not.toHaveBeenCalled();
	});

	it('rejects a stale principal for a different deployment instance with the same scope', async () => {
		const first = loadDeploymentConfig(environment);
		const replacement = loadDeploymentConfig({
			...environment,
			SEMMACHINA_GRAPHQL_URL: 'http://127.0.0.1:8081/graphql'
		});
		const fetcher = vi.fn<typeof fetch>();
		const adapter = createWorldProjectionAdapter(replacement, fetcher);
		await expect(adapter.projectWorld(issueProjectionPrincipal(first))).rejects.toMatchObject({
			code: 'unauthorized'
		});
		expect(fetcher).not.toHaveBeenCalled();
	});

	it('uses only the dedicated server token when auth_proxy posture is configured', async () => {
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_GRAPHQL_URL: 'https://graph.example.test/graphql',
			SEMMACHINA_GRAPHQL_POSTURE: 'auth_proxy',
			SEMMACHINA_GRAPHQL_AUTH_TOKEN: 'server-only-proxy-token'
		});
		const fetcher = queuedFetch([jsonResponse({ data: { entitiesByPrefix: entityPage([]) } })]);
		await createWorldProjectionAdapter(config, fetcher).projectWorld(
			issueProjectionPrincipal(config)
		);
		const headers = new Headers(fetcher.mock.calls[0][1]?.headers);
		expect(headers.get('authorization')).toBe('Bearer server-only-proxy-token');
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('strips raw entity state and projects exact labels, authored coordinates, and directed edges', async () => {
		const config = loadDeploymentConfig(environment);
		const principal = issueProjectionPrincipal(config);
		const located = entity(LOCATION_A, 'Fete Green');
		located.triples.push(
			{ subject: LOCATION_A, predicate: 'geo.location.latitude', object: 51.5 },
			{ subject: LOCATION_A, predicate: 'geo.location.longitude', object: -0.1 },
			{
				subject: LOCATION_A,
				predicate: 'location.relation.connects-to',
				object: LOCATION_B
			},
			{
				subject: LOCATION_A,
				predicate: 'world.entity.description',
				object: 'must not leak'
			}
		);
		const fetcher = queuedFetch([
			jsonResponse({
				data: { entitiesByPrefix: entityPage([located, entity(LOCATION_B, 'Prize Maze')]) }
			}),
			jsonResponse({
				data: {
					pathSearch: pathSearchResult(LOCATION_A, [
						{
							from: LOCATION_A,
							to: LOCATION_B,
							predicate: 'location.relation.connects-to'
						}
					])
				}
			}),
			jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_B) } })
		]);
		const result = await createWorldProjectionAdapter(config, fetcher).projectWorld(principal);
		expect(result).toEqual({
			places: [
				{
					id: LOCATION_A,
					label: 'Fete Green',
					position: { latitude: 51.5, longitude: -0.1 },
					connections: [LOCATION_B]
				},
				{ id: LOCATION_B, label: 'Prize Maze', connections: [] }
			],
			clock: { state: 'not_configured' }
		});
		expect(JSON.stringify(result)).not.toContain('must not leak');
		expect(JSON.stringify(result)).not.toContain('storage_ref');
	});

	it.each([
		[
			'out-of-prefix entity',
			{ data: { entitiesByPrefix: entityPage([entity(FOREIGN_LOCATION)]) } }
		],
		[
			'component-prefix collision',
			{
				data: {
					entitiesByPrefix: entityPage([
						entity('c360.semmachina.bellweather10.world.location.green')
					])
				}
			}
		],
		['GraphQL error', { errors: [{ message: 'backend detail' }] }],
		['missing field', { data: {} }],
		['wrong root shape', { data: { entitiesByPrefix: {} } }]
	])('fails the whole projection for %s', async (_name, response) => {
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(config, queuedFetch([jsonResponse(response)]));
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			name: 'ProjectionError'
		});
	});

	it('fails conservatively when prefix enumeration reaches its silent-truncation limit', async () => {
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({
					data: {
						entitiesByPrefix: entityPage(
							Array.from({ length: 1000 }, (_, index) =>
								entity(`c360.semmachina.bellweather.world.location.place-${index}`)
							)
						)
					}
				})
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'projection_capacity_exceeded'
		});
	});

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('rejects an out-of-prefix indexed edge including unrelated predicates instead of filtering it', async () => {
		const config = loadDeploymentConfig(environment);
		for (const predicate of ['location.relation.connects-to', 'world.entity.belongs-to']) {
			const adapter = createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A)]) } }),
					jsonResponse({
						data: {
							pathSearch: pathSearchResult(LOCATION_A, [
								{
									from: LOCATION_A,
									to: FOREIGN_LOCATION,
									predicate
								}
							])
						}
					})
				])
			);
			await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
				code: 'scope_violation'
			});
		}
	});

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('validates then omits a well-formed in-scope non-map indexed edge', async () => {
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A)]) } }),
				jsonResponse({
					data: {
						pathSearch: pathSearchResult(LOCATION_A, [
							{
								from: LOCATION_A,
								to: CLOCK_ID,
								predicate: 'world.entity.belongs-to'
							}
						])
					}
				})
			])
		);
		expect(await adapter.projectWorld(issueProjectionPrincipal(config))).toEqual({
			places: [{ id: LOCATION_A, label: 'A place', connections: [] }],
			clock: { state: 'not_configured' }
		});
	});

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('rejects a dangling authored connection before querying pathSearch', async () => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A);
		place.triples.push({
			subject: LOCATION_A,
			predicate: 'location.relation.connects-to',
			object: LOCATION_B
		});
		const fetcher = queuedFetch([
			jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } })
		]);
		const adapter = createWorldProjectionAdapter(config, fetcher);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'dangling_relationship'
		});
		expect(fetcher).toHaveBeenCalledTimes(1);
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('accepts canonical pathSearch edge fields but rejects beta.159 aliases', async () => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A);
		place.triples.push({
			subject: LOCATION_A,
			predicate: 'location.relation.connects-to',
			object: LOCATION_B
		});
		const places = { data: { entitiesByPrefix: entityPage([place, entity(LOCATION_B)]) } };
		const corrected = {
			data: {
				pathSearch: pathSearchResult(LOCATION_A, [
					{ from: LOCATION_A, to: LOCATION_B, predicate: 'location.relation.connects-to' }
				])
			}
		};
		const valid = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse(places),
				jsonResponse(corrected),
				jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_B) } })
			])
		);
		const validProjection = await valid.projectWorld(issueProjectionPrincipal(config));
		expect(validProjection.places[0].connections).toEqual([LOCATION_B]);

		const conflicting = {
			data: {
				pathSearch: {
					entities: [
						{ id: LOCATION_A, depth: 0 },
						{ id: LOCATION_B, depth: 1 }
					],
					paths: [
						[],
						[
							{
								from: LOCATION_A,
								to: LOCATION_B,
								predicate: 'location.relation.connects-to',
								from_entity_id: LOCATION_B,
								to_entity_id: LOCATION_A,
								edge_type: 'location.relation.connects-to'
							}
						]
					],
					truncated: false
				}
			}
		};
		const invalid = createWorldProjectionAdapter(
			config,
			queuedFetch([jsonResponse(places), jsonResponse(conflicting)])
		);
		await expect(invalid.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'invalid_upstream'
		});
	});

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('enforces byte cap, pathSearch truncation, and damagedEntities without partial projections', async () => {
		const config = loadDeploymentConfig(environment);
		const oversized = jsonResponse({
			data: { entitiesByPrefix: entityPage([]) },
			padding: 'x'.repeat(MAX_GRAPHQL_RESPONSE_BYTES)
		});
		const byteLimited = createWorldProjectionAdapter(config, queuedFetch([oversized]));
		await expect(byteLimited.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'projection_capacity_exceeded'
		});

		const damaged = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({
					data: { entitiesByPrefix: entityPage([]) },
					extensions: { damagedEntities: 1 }
				})
			])
		);
		await expect(damaged.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'invalid_upstream'
		});

		const place = entity(LOCATION_A);
		place.triples.push({
			subject: LOCATION_A,
			predicate: 'location.relation.connects-to',
			object: LOCATION_B
		});
		const truncated = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([place, entity(LOCATION_B)]) } }),
				jsonResponse({
					data: {
						pathSearch: pathSearchResult(
							LOCATION_A,
							[{ from: LOCATION_A, to: LOCATION_B, predicate: 'location.relation.connects-to' }],
							true
						)
					}
				})
			])
		);
		await expect(truncated.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'projection_capacity_exceeded'
		});
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		[
			'duplicate label',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push({
					subject: LOCATION_A,
					predicate: 'world.entity.name',
					object: 'Other'
				})
		],
		[
			'partial coordinate',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push({
					subject: LOCATION_A,
					predicate: 'geo.location.latitude',
					object: 42
				})
		],
		[
			'malformed coordinate',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push(
					{
						subject: LOCATION_A,
						predicate: 'geo.location.latitude',
						object: 'north'
					},
					{ subject: LOCATION_A, predicate: 'geo.location.longitude', object: 2 }
				)
		],
		[
			'foreign triple subject',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push({
					subject: FOREIGN_LOCATION,
					predicate: 'world.entity.name',
					object: 'Other'
				})
		]
	])('rejects over-broad or malformed place data: %s', async (_name, mutate) => {
		const candidate = entity(LOCATION_A);
		mutate(candidate);
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([jsonResponse({ data: { entitiesByPrefix: entityPage([candidate]) } })])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			name: 'ProjectionError'
		});
	});

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('refuses a depth-1 repeat of startEntity on any predicate in pathSearch', async () => {
		const config = loadDeploymentConfig(environment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([entity(LOCATION_A)]) } }),
				jsonResponse({
					data: {
						pathSearch: pathSearchResult(LOCATION_A, [
							{
								from: LOCATION_A,
								to: LOCATION_A,
								predicate: 'world.entity.belongs-to'
							}
						])
					}
				})
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'invalid_upstream'
		});
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		[
			'extra datatype key on triple',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push({
					subject: LOCATION_A,
					predicate: 'world.entity.description',
					object: 'private',
					datatype: 'xsd:string'
				}),
			'invalid_upstream'
		],
		[
			'extra source metadata key on triple',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push({
					subject: LOCATION_A,
					predicate: 'world.entity.description',
					object: 'private',
					source: 'author'
				}),
			'invalid_upstream'
		],
		[
			'numeric world.entity.description on location',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push({
					subject: LOCATION_A,
					predicate: 'world.entity.description',
					object: 99
				}),
			'invalid_upstream'
		],
		[
			'foreign world.relation.knows hidden behind a non-projected predicate',
			(candidate: ReturnType<typeof entity>) =>
				candidate.triples.push({
					subject: LOCATION_A,
					predicate: 'world.relation.knows',
					object: FOREIGN_LOCATION
				}),
			'scope_violation'
		]
	])(
		'rejects extra triple keys or declared-reference violation: %s',
		async (_name, mutate, code) => {
			const config = loadDeploymentConfig(environment);
			const candidate = entity(LOCATION_A);
			mutate(candidate);
			const adapter = createWorldProjectionAdapter(
				config,
				queuedFetch([jsonResponse({ data: { entitiesByPrefix: entityPage([candidate]) } })])
			);
			await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
				code
			});
		}
	);

	it('returns not_configured without issuing an exact entity query', async () => {
		const fetcher = queuedFetch([jsonResponse({ data: { entitiesByPrefix: entityPage([]) } })]);
		const config = loadDeploymentConfig(environment);
		const result = await createWorldProjectionAdapter(config, fetcher).projectWorld(
			issueProjectionPrincipal(config)
		);
		expect(result.clock).toEqual({ state: 'not_configured' });
		expect(fetcher).toHaveBeenCalledTimes(1);
	});

	it.each([
		['missing', []],
		['ambiguous', [1, 2]],
		['malformed', ['noon']]
	])('rejects a configured clock fact that is %s', async (_name, values) => {
		const clockEnvironment = {
			...environment,
			SEMMACHINA_CLOCK_ENTITY_ID: CLOCK_ID,
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		};
		const clockEntity = {
			id: CLOCK_ID,
			triples: values.map((value) => ({
				subject: CLOCK_ID,
				predicate: 'campaign.clock.current',
				object: value
			}))
		};
		const config = loadDeploymentConfig(clockEnvironment);
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
				jsonResponse({ data: { entity: exactEntity(clockEntity) } })
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'invalid_clock'
		});
	});

	it('uses the fixed exact entity query for a configured clock', async () => {
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_CLOCK_ENTITY_ID: CLOCK_ID,
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		const fetcher = queuedFetch([
			jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
			jsonResponse({
				data: {
					entity: exactEntity({
						id: CLOCK_ID,
						triples: [
							{
								subject: CLOCK_ID,
								predicate: 'campaign.clock.current',
								object: 317
							}
						]
					})
				}
			})
		]);
		const result = await createWorldProjectionAdapter(config, fetcher).projectWorld(
			issueProjectionPrincipal(config)
		);
		expect(result.clock).toEqual({
			state: 'configured',
			label: 'Village time',
			value: 317,
			unit: 'minute'
		});
		const finalBody = JSON.parse(String(fetcher.mock.calls.at(-1)?.[1]?.body));
		expect(finalBody).toEqual({ query: ENTITY_QUERY, variables: { id: CLOCK_ID } });
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('rejects a configured clock triple carrying an extra datatype key', async () => {
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_CLOCK_ENTITY_ID: CLOCK_ID,
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		const adapter = createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
				jsonResponse({
					data: {
						entity: exactEntity({
							id: CLOCK_ID,
							triples: [
								{
									subject: CLOCK_ID,
									predicate: 'campaign.clock.current',
									object: 317,
									datatype: 'xsd:double'
								}
							]
						})
					}
				})
			])
		);
		await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
			code: 'invalid_clock'
		});
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('accepts valid companion.bond.hint-level string and positive ordinal siblings on map reads', async () => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A, 'Market Square');
		place.triples.push(
			{ subject: LOCATION_A, predicate: 'companion.bond.hint-level', object: 'nudge' },
			{ subject: LOCATION_A, predicate: 'case.requirement.suspects', object: 2 },
			{ subject: LOCATION_A, predicate: 'case.timeline.order', object: 1 }
		);
		const result = await createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
				jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A, []) } })
			])
		).projectWorld(issueProjectionPrincipal(config));
		expect(result.places).toHaveLength(1);
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['numeric companion.bond.hint-level', 'companion.bond.hint-level', 2],
		['unknown companion.bond.hint-level', 'companion.bond.hint-level', 'reveal-the-culprit'],
		['negative case.requirement.suspects', 'case.requirement.suspects', -1],
		['zero case.requirement.suspects', 'case.requirement.suspects', 0],
		['fractional case.timeline.order', 'case.timeline.order', 1.5],
		[
			'trailing-hyphen predicate',
			'world.relation.knows-',
			'c360.semmachina.bellweather.world.character.ada'
		]
	] as const)(
		'rejects %s on a map location read',
		async (_name, siblingPredicate, siblingObject) => {
			const config = loadDeploymentConfig(environment);
			const place = entity(LOCATION_A, 'Market Square');
			place.triples.push({
				subject: LOCATION_A,
				predicate: siblingPredicate,
				object: siblingObject
			});
			await expect(
				createWorldProjectionAdapter(
					config,
					queuedFetch([
						jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
						jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A, []) } })
					])
				).projectWorld(issueProjectionPrincipal(config))
			).rejects.toMatchObject({ code: 'invalid_upstream' });
		}
	);

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('accepts spaced empty start path [ ] in pathSearch JSON responses', async () => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A, 'Market Square');
		const spacedResponse = new Response(
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":0}],"paths":[[ ]],"truncated":false}}}`,
			{ status: 200, headers: { 'content-type': 'application/json' } }
		);
		const result = await createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
				spacedResponse
			])
		).projectWorld(issueProjectionPrincipal(config));
		expect(result.places).toHaveLength(1);
		expect(result.places[0].connections).toEqual([]);
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		[
			'uppercase DEPTH key',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","DEPTH":0}],"paths":[[]],"truncated":false}}}`,
			'invalid_upstream'
		],
		[
			'surface-invalid entity id Side_Door on unrelated edge',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":0},{"id":"c360.semmachina.bellweather.world.location.Side_Door","depth":1}],"paths":[[],[{"from":"${LOCATION_A}","to":"c360.semmachina.bellweather.world.location.Side_Door","predicate":"world.relation.knows"}]],"truncated":false}}}`,
			'scope_violation'
		],
		[
			'trailing-hyphen predicate on unrelated edge',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":0},{"id":"${LOCATION_B}","depth":1}],"paths":[[],[{"from":"${LOCATION_A}","to":"${LOCATION_B}","predicate":"world.relation.knows-"}]],"truncated":false}}}`,
			'invalid_upstream'
		],
		[
			'null start depth',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":null}],"paths":[[]],"truncated":false}}}`,
			'invalid_upstream'
		],
		[
			'null truncated',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":0}],"paths":[[]],"truncated":null}}}`,
			'invalid_upstream'
		],
		[
			'null errors',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":0}],"paths":[[]],"truncated":false}},"errors":null}`,
			'invalid_upstream'
		],
		[
			'null extensions',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":0}],"paths":[[]],"truncated":false}},"extensions":null}`,
			'invalid_upstream'
		],
		[
			'null damagedEntities',
			`{"data":{"pathSearch":{"entities":[{"id":"${LOCATION_A}","depth":0}],"paths":[[]],"truncated":false}},"extensions":{"damagedEntities":null}}`,
			'invalid_upstream'
		]
	] as const)('rejects %s in pathSearch responses', async (_name, body, expectedCode) => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A, 'Market Square');
		await expect(
			createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
					new Response(body, {
						status: 200,
						headers: { 'content-type': 'application/json' }
					})
				])
			).projectWorld(issueProjectionPrincipal(config))
		).rejects.toMatchObject({ code: expectedCode });
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('accepts empty errors array and zero damagedEntities on pathSearch responses', async () => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A, 'Market Square');
		const result = await createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
				jsonResponse({
					data: { pathSearch: pathSearchResult(LOCATION_A, []) },
					errors: [],
					extensions: { damagedEntities: 0 }
				})
			])
		).projectWorld(issueProjectionPrincipal(config));
		expect(result.places).toHaveLength(1);
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['negative turn.resume.attempts', 'turn.resume.attempts', -1],
		['zero turn.resume.attempts', 'turn.resume.attempts', 0],
		['empty world.entity.description', 'world.entity.description', ''],
		['513-byte ASCII world.entity.description', 'world.entity.description', 'a'.repeat(513)],
		['513-byte multibyte world.entity.description', 'world.entity.description', '€'.repeat(171)]
	] as const)('rejects %s on map location reads', async (_label, siblingPredicate, value) => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A, 'Market Square');
		place.triples.push({ subject: LOCATION_A, predicate: siblingPredicate, object: value });
		await expect(
			createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
					jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A, []) } })
				])
			).projectWorld(issueProjectionPrincipal(config))
		).rejects.toMatchObject({ code: 'invalid_upstream' });
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['513-byte ASCII world.entity.name', 'a'.repeat(513)],
		['513-byte multibyte world.entity.name', '€'.repeat(171)]
	] as const)('rejects %s on map location reads', async (_label, badName) => {
		const config = loadDeploymentConfig(environment);
		const place = entity(LOCATION_A, badName);
		await expect(
			createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
					jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A, []) } })
				])
			).projectWorld(issueProjectionPrincipal(config))
		).rejects.toMatchObject({ code: 'invalid_upstream' });
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['512-byte ASCII', 'a'.repeat(512)],
		['510-byte multibyte UTF-8', '€'.repeat(170)],
		['6-part-ID-shaped display text', LOCATION_B]
	] as const)(
		'accepts %s for world.entity.name, world.entity.description, and turn.resume.attempts=1 on map reads',
		async (_label, textValue) => {
			const config = loadDeploymentConfig(environment);
			const place = entity(LOCATION_A, textValue);
			place.triples.push(
				{ subject: LOCATION_A, predicate: 'world.entity.description', object: textValue },
				{ subject: LOCATION_A, predicate: 'turn.resume.attempts', object: 1 }
			);
			const result = await createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([place]) } }),
					jsonResponse({ data: { pathSearch: pathSearchResult(LOCATION_A, []) } })
				])
			).projectWorld(issueProjectionPrincipal(config));
			expect(result.places).toHaveLength(1);
			expect(result.places[0].label).toBe(textValue);
		}
	);

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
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
		'enforces closed-vocabulary %s membership on exact-clock adapter reads',
		async (closedPredicate, validValue, invalidValue) => {
			const characterId = 'c360.semmachina.bellweather.world.character.ada';
			const config = loadDeploymentConfig({
				...environment,
				SEMMACHINA_CLOCK_ENTITY_ID: characterId,
				SEMMACHINA_CLOCK_PREDICATE: 'character.attribute.health',
				SEMMACHINA_CLOCK_LABEL: 'Health',
				SEMMACHINA_CLOCK_UNIT: 'hp',
				SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
			});

			const validResult = await createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
					jsonResponse({
						data: {
							entity: exactEntity({
								id: characterId,
								triples: [
									{ subject: characterId, predicate: 'character.attribute.health', object: 3 },
									{ subject: characterId, predicate: closedPredicate, object: validValue }
								]
							})
						}
					})
				])
			).projectWorld(issueProjectionPrincipal(config));
			expect(validResult.clock).toEqual({
				state: 'configured',
				label: 'Health',
				value: 3,
				unit: 'hp'
			});

			await expect(
				createWorldProjectionAdapter(
					config,
					queuedFetch([
						jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
						jsonResponse({
							data: {
								entity: exactEntity({
									id: characterId,
									triples: [
										{ subject: characterId, predicate: 'character.attribute.health', object: 3 },
										{ subject: characterId, predicate: closedPredicate, object: invalidValue }
									]
								})
							}
						})
					])
				).projectWorld(issueProjectionPrincipal(config))
			).rejects.toMatchObject({ code: 'invalid_clock' });
		}
	);

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['root', { data: { entitiesByPrefix: entityPage([]) }, unexpectedRoot: true }],
		['data', { data: { entitiesByPrefix: entityPage([]), extraField: null } }],
		[
			'extensions',
			{
				data: { entitiesByPrefix: entityPage([]) },
				extensions: { damagedEntities: 0, extraExt: 1 }
			}
		]
	] as const)(
		'rejects unexpected %s key on entitiesByPrefix envelope',
		async (_level, envelope) => {
			const config = loadDeploymentConfig(environment);
			await expect(
				createWorldProjectionAdapter(config, queuedFetch([jsonResponse(envelope)])).projectWorld(
					issueProjectionPrincipal(config)
				)
			).rejects.toMatchObject({ code: 'invalid_upstream' });
		}
	);

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		[
			'root',
			{
				data: {
					entity: exactEntity({
						id: CLOCK_ID,
						triples: [{ subject: CLOCK_ID, predicate: 'campaign.clock.current', object: 317 }]
					})
				},
				unexpectedRoot: true
			}
		],
		[
			'data',
			{
				data: {
					entity: exactEntity({
						id: CLOCK_ID,
						triples: [{ subject: CLOCK_ID, predicate: 'campaign.clock.current', object: 317 }]
					}),
					extraField: null
				}
			}
		],
		[
			'extensions',
			{
				data: {
					entity: exactEntity({
						id: CLOCK_ID,
						triples: [{ subject: CLOCK_ID, predicate: 'campaign.clock.current', object: 317 }]
					})
				},
				extensions: { damagedEntities: 0, extraExt: 1 }
			}
		]
	] as const)('rejects unexpected %s key on exact entity envelope', async (_level, envelope) => {
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_CLOCK_ENTITY_ID: CLOCK_ID,
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		await expect(
			createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
					jsonResponse(envelope)
				])
			).projectWorld(issueProjectionPrincipal(config))
		).rejects.toMatchObject({ code: 'invalid_upstream' });
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('accepts empty errors array and zero damagedEntities on page and exact entity envelopes', async () => {
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_CLOCK_ENTITY_ID: CLOCK_ID,
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		const result = await createWorldProjectionAdapter(
			config,
			queuedFetch([
				jsonResponse({
					data: { entitiesByPrefix: entityPage([]) },
					errors: [],
					extensions: { damagedEntities: 0 }
				}),
				jsonResponse({
					data: {
						entity: exactEntity({
							id: CLOCK_ID,
							triples: [{ subject: CLOCK_ID, predicate: 'campaign.clock.current', object: 317 }]
						})
					},
					errors: [],
					extensions: { damagedEntities: 0 }
				})
			])
		).projectWorld(issueProjectionPrincipal(config));
		expect(result.clock).toEqual({
			state: 'configured',
			label: 'Village time',
			value: 317,
			unit: 'minute'
		});
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each(['rule', 'operator', 'component', 'framework'] as const)(
		'accepts registered case.transition.source %s on exact-clock adapter reads',
		async (source) => {
			const caseId = 'c360.semmachina.bellweather.mystery.case.main';
			const config = loadDeploymentConfig({
				...environment,
				SEMMACHINA_CLOCK_ENTITY_ID: caseId,
				SEMMACHINA_CLOCK_PREDICATE: 'case.requirement.suspects',
				SEMMACHINA_CLOCK_LABEL: 'Suspects',
				SEMMACHINA_CLOCK_UNIT: 'suspect',
				SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
			});
			const result = await createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
					jsonResponse({
						data: {
							entity: exactEntity({
								id: caseId,
								triples: [
									{ subject: caseId, predicate: 'case.requirement.suspects', object: 3 },
									{ subject: caseId, predicate: 'case.transition.source', object: source }
								]
							})
						}
					})
				])
			).projectWorld(issueProjectionPrincipal(config));
			expect(result.clock).toEqual({
				state: 'configured',
				label: 'Suspects',
				value: 3,
				unit: 'suspect'
			});
		}
	);

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it('rejects unregistered case.transition.source on exact-clock adapter reads', async () => {
		const caseId = 'c360.semmachina.bellweather.mystery.case.main';
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_CLOCK_ENTITY_ID: caseId,
			SEMMACHINA_CLOCK_PREDICATE: 'case.requirement.suspects',
			SEMMACHINA_CLOCK_LABEL: 'Suspects',
			SEMMACHINA_CLOCK_UNIT: 'suspect',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		await expect(
			createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
					jsonResponse({
						data: {
							entity: exactEntity({
								id: caseId,
								triples: [
									{ subject: caseId, predicate: 'case.requirement.suspects', object: 3 },
									{ subject: caseId, predicate: 'case.transition.source', object: 'unregistered' }
								]
							})
						}
					})
				])
			).projectWorld(issueProjectionPrincipal(config))
		).rejects.toMatchObject({ code: 'invalid_clock' });
	});

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		['boolean world.entity.name', 'world.entity.name', true],
		['numeric world.entity.description', 'world.entity.description', 42],
		['out-of-range geo.location.latitude', 'geo.location.latitude', 120]
	])(
		'fails closed when exact clock read carries malformed declared literal %s',
		async (_label, literalPredicate, badValue) => {
			const config = loadDeploymentConfig({
				...environment,
				SEMMACHINA_CLOCK_ENTITY_ID: CLOCK_ID,
				SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
				SEMMACHINA_CLOCK_LABEL: 'Village time',
				SEMMACHINA_CLOCK_UNIT: 'minute',
				SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
			});
			const adapter = createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
					jsonResponse({
						data: {
							entity: exactEntity({
								id: CLOCK_ID,
								triples: [
									{ subject: CLOCK_ID, predicate: 'campaign.clock.current', object: 317 },
									{ subject: CLOCK_ID, predicate: literalPredicate, object: badValue }
								]
							})
						}
					})
				])
			);
			await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
				code: 'invalid_clock'
			});
		}
	);

	// spec: world-graph-projection / Raw GraphQL responses become closed DTOs only after full validation
	it.each([
		[
			'world.location.current on character clock read',
			'c360.semmachina.bellweather.world.character.rowan',
			'world.location.current',
			FOREIGN_LOCATION
		],
		[
			'case.solution.method on case clock read',
			'c360.semmachina.bellweather.mystery.case.main',
			'case.solution.method',
			'other.semmachina.bellweather.world.item.poison'
		],
		[
			'case.solution.motive on case clock read',
			'c360.semmachina.bellweather.mystery.case.main',
			'case.solution.motive',
			'other.semmachina.bellweather.mystery.evidence.ledger'
		]
	])(
		'fails closed with no value when exact clock read carries out-of-world %s',
		async (_label, clockEntityId, refPredicate, foreignTarget) => {
			const config = loadDeploymentConfig({
				...environment,
				SEMMACHINA_CLOCK_ENTITY_ID: clockEntityId,
				SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
				SEMMACHINA_CLOCK_LABEL: 'Village time',
				SEMMACHINA_CLOCK_UNIT: 'minute',
				SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
			});
			const adapter = createWorldProjectionAdapter(
				config,
				queuedFetch([
					jsonResponse({ data: { entitiesByPrefix: entityPage([]) } }),
					jsonResponse({
						data: {
							entity: exactEntity({
								id: clockEntityId,
								triples: [
									{ subject: clockEntityId, predicate: 'campaign.clock.current', object: 317 },
									{ subject: clockEntityId, predicate: refPredicate, object: foreignTarget }
								]
							})
						}
					})
				])
			);
			await expect(adapter.projectWorld(issueProjectionPrincipal(config))).rejects.toMatchObject({
				code: 'scope_violation'
			});
		}
	);

	// spec: world-graph-projection / Exhaustive map discovery follows bounded beta.160 pages
	it('supports 999 places and enforces the 499 vs 500 distinct-neighbor pathSearch boundary', async () => {
		const config = loadDeploymentConfig({
			...environment,
			SEMMACHINA_GRAPHQL_PROJECTION_DEADLINE_MS: '30000'
		});
		const locations = Array.from({ length: 999 }, (_, index) =>
			entity(
				`c360.semmachina.bellweather.world.location.place-${String(index).padStart(3, '0')}`,
				`Place ${index}`
			)
		);
		const ids = locations.map((location) => location.id);
		const source = locations[0];
		const neighborIds = ids.slice(1, MAX_NEIGHBORS_PER_PLACE);
		source.triples.push(
			...neighborIds.map((target) => ({
				subject: source.id,
				predicate: 'location.relation.connects-to',
				object: target
			}))
		);
		const edges = [
			...neighborIds.map((target) => ({
				from: source.id,
				to: target,
				predicate: 'location.relation.connects-to'
			})),
			{
				from: source.id,
				to: CLOCK_ID,
				predicate: 'world.entity.belongs-to'
			}
		];
		expect(edges).toHaveLength(MAX_NEIGHBORS_PER_PLACE);
		const fetcher = vi.fn<typeof fetch>(async (_input, init) => {
			const body = JSON.parse(String(init?.body)) as {
				query: string;
				variables: { startEntity?: string; cursor?: string | null };
			};
			if (body.query === LOCATIONS_QUERY) {
				const start = body.variables.cursor === null ? 0 : Number(body.variables.cursor);
				const end = Math.min(start + 200, locations.length);
				return jsonResponse({
					data: {
						entitiesByPrefix: entityPage(
							locations.slice(start, end),
							end < locations.length ? String(end) : null
						)
					}
				});
			}
			const startEntity = body.variables.startEntity ?? source.id;
			return jsonResponse({
				data: {
					pathSearch: pathSearchResult(startEntity, startEntity === source.id ? edges : [])
				}
			});
		});
		const projection = await createWorldProjectionAdapter(config, fetcher).projectWorld(
			issueProjectionPrincipal(config)
		);
		expect(projection.places).toHaveLength(999);
		expect(projection.places.find((place) => place.id === source.id)?.connections).toHaveLength(
			MAX_NEIGHBORS_PER_PLACE - 1
		);
		expect(fetcher).toHaveBeenCalledTimes(1004);

		// 500th distinct outgoing neighbor hits SemEngine's maxNodes=500 cap (truncated: true) and fails closed.
		const overCapLocations = Array.from({ length: 501 }, (_, index) =>
			entity(
				`c360.semmachina.bellweather.world.location.hub-${String(index).padStart(3, '0')}`,
				`Hub ${index}`
			)
		);
		const hub = overCapLocations[0];
		const hubTargets = overCapLocations.slice(1).map((loc) => loc.id);
		hub.triples.push(
			...hubTargets.map((target) => ({
				subject: hub.id,
				predicate: 'location.relation.connects-to',
				object: target
			}))
		);
		const overCapFetcher = vi.fn<typeof fetch>(async (_input, init) => {
			const body = JSON.parse(String(init?.body)) as {
				query: string;
				variables: { cursor?: string | null };
			};
			if (body.query === LOCATIONS_QUERY) {
				const start = body.variables.cursor === null ? 0 : Number(body.variables.cursor);
				const end = Math.min(start + 200, overCapLocations.length);
				return jsonResponse({
					data: {
						entitiesByPrefix: entityPage(
							overCapLocations.slice(start, end),
							end < overCapLocations.length ? String(end) : null
						)
					}
				});
			}
			return jsonResponse({
				data: {
					pathSearch: pathSearchResult(
						hub.id,
						hubTargets.slice(0, MAX_NEIGHBORS_PER_PLACE).map((target) => ({
							from: hub.id,
							to: target,
							predicate: 'location.relation.connects-to'
						})),
						true
					)
				}
			});
		});
		await expect(
			createWorldProjectionAdapter(config, overCapFetcher).projectWorld(
				issueProjectionPrincipal(config)
			)
		).rejects.toMatchObject({ code: 'projection_capacity_exceeded' });
	});

	it.each(['request', 'body'] as const)(
		'aborts a stalled upstream %s at the overall projection deadline',
		async (stall) => {
			vi.useFakeTimers();
			try {
				const config = loadDeploymentConfig(environment);
				const fetcher = vi.fn<typeof fetch>(async () => {
					if (stall === 'request') return new Promise<Response>(() => undefined);
					return new Response(new ReadableStream<Uint8Array>({ start() {} }), {
						headers: { 'content-type': 'application/json' }
					});
				});
				const pending = createWorldProjectionAdapter(config, fetcher, {
					deadlineMs: 25
				}).projectWorld(issueProjectionPrincipal(config));
				const assertion = expect(pending).rejects.toMatchObject({ code: 'upstream_unavailable' });
				await vi.advanceTimersByTimeAsync(25);
				await assertion;
			} finally {
				vi.useRealTimers();
			}
		}
	);

	it('does not expose or call unsafe global spatial search', () => {
		const fetcher = vi.fn<typeof fetch>();
		const adapter = createWorldProjectionAdapter(loadDeploymentConfig(environment), fetcher);
		expect(adapter).not.toHaveProperty('spatialSearch');
		expect(fetcher).not.toHaveBeenCalled();
	});
});
