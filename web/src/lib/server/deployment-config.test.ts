import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';

import { isLocationEntityId, isScopedEntityId, loadDeploymentConfig } from './deployment-config';

const baseEnvironment = {
	SEMMACHINA_GRAPHQL_URL: 'http://127.0.0.1:8080/graphql',
	SEMMACHINA_GRAPHQL_POSTURE: 'loopback',
	SEMMACHINA_WORLD_ORG: 'c360',
	SEMMACHINA_WORLD_NAMESPACE: 'bellweather',
	SEMMACHINA_WORLD_TEMPLATE: 'bellweather-maze'
} as const;

describe('loadDeploymentConfig', () => {
	// spec: world-loading / Deterministic canonical entity ID derivation
	it('derives and freezes the active base and location prefixes matching Go boot DefaultPlatform when platform is omitted', () => {
		const goBootConfig = readFileSync(
			resolve(process.cwd(), '..', 'internal', 'boot', 'config.go'),
			'utf8'
		);
		const defaultPlatformMatch = goBootConfig.match(/DefaultPlatform\s*=\s*"([^"]+)"/);
		expect(defaultPlatformMatch?.[1]).toBe('local');

		const config = loadDeploymentConfig(baseEnvironment);
		expect(config.scope).toEqual({
			organization: 'c360',
			platform: defaultPlatformMatch?.[1],
			worldNamespace: 'bellweather',
			template: 'bellweather-maze',
			basePrefix: 'c360.local.bellweather',
			locationPrefix: 'c360.local.bellweather.world.location'
		});
		expect(
			isScopedEntityId('c360.local.bellweather.world.player.rowan', config.scope.basePrefix)
		).toBe(true);
		expect(
			isLocationEntityId(
				'c360.local.bellweather.world.location.fete-green-place',
				config.scope.locationPrefix
			)
		).toBe(true);
		expect(
			isScopedEntityId('c360.semmachina.bellweather.world.player.rowan', config.scope.basePrefix)
		).toBe(false);
		expect(Object.isFrozen(config)).toBe(true);
		expect(Object.isFrozen(config.scope)).toBe(true);
	});

	// spec: world-loading / Deterministic canonical entity ID derivation
	it('uses configured non-default platform in ADR-102 scope prefixes and clock checks', () => {
		const config = loadDeploymentConfig({
			...baseEnvironment,
			SEMMACHINA_WORLD_PLATFORM: 'dep1',
			SEMMACHINA_CLOCK_ENTITY_ID: 'c360.dep1.bellweather.engine.campaign.main',
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		expect(config.scope).toEqual({
			organization: 'c360',
			platform: 'dep1',
			worldNamespace: 'bellweather',
			template: 'bellweather-maze',
			basePrefix: 'c360.dep1.bellweather',
			locationPrefix: 'c360.dep1.bellweather.world.location'
		});
		expect(config.clock).toMatchObject({
			state: 'configured',
			entityId: 'c360.dep1.bellweather.engine.campaign.main'
		});
	});

	it.each([
		['SEMMACHINA_GRAPHQL_URL', ''],
		['SEMMACHINA_GRAPHQL_URL', 'file:///tmp/graph'],
		['SEMMACHINA_GRAPHQL_URL', 'http://user:secret@127.0.0.1/graphql'],
		['SEMMACHINA_WORLD_ORG', 'bad.org'],
		['SEMMACHINA_WORLD_PLATFORM', ''],
		['SEMMACHINA_WORLD_PLATFORM', 'bad.platform'],
		['SEMMACHINA_WORLD_NAMESPACE', ''],
		['SEMMACHINA_WORLD_TEMPLATE', 'bad/template'],
		['SEMMACHINA_GRAPHQL_POSTURE', 'private_network']
	])('fails closed for invalid server configuration %s=%s', (key, value) => {
		expect(() => loadDeploymentConfig({ ...baseEnvironment, [key]: value })).toThrow();
	});

	it('requires the endpoint to match its declared deployment posture', () => {
		expect(() =>
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'http://graph.example.test/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: 'loopback'
			})
		).toThrow();
		expect(() =>
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'http://localhost:8080/graphql'
			})
		).toThrow();
		expect(() =>
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'http://graph.example.test/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: 'auth_proxy'
			})
		).toThrow();
		expect(() =>
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'https://graph.example.test/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: 'auth_proxy'
			})
		).toThrow();
		expect(
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'https://graph.example.test/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: 'auth_proxy',
				SEMMACHINA_GRAPHQL_AUTH_TOKEN: 'server-only-proxy-token'
			}).graphql.posture
		).toBe('auth_proxy');
		expect(() =>
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'http://192.168.1.20/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: undefined
			})
		).toThrow();
		expect(
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'http://graph.internal/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: 'network_policy'
			}).graphql.posture
		).toBe('network_policy');
		expect(
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_URL: 'http://[::1]:8080/graphql'
			}).graphql.posture
		).toBe('loopback');
		expect(() =>
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_AUTH_TOKEN: 'server-only-proxy-token'
			})
		).toThrow();
	});

	it('creates a fresh opaque deployment identity for each assembled configuration', () => {
		expect(loadDeploymentConfig(baseEnvironment).deploymentInstance).not.toBe(
			loadDeploymentConfig(baseEnvironment).deploymentInstance
		);
	});

	it('pins beta.160 prefix page and aggregate caps rather than accepting env authority', () => {
		const graphql = loadDeploymentConfig({
			...baseEnvironment,
			SEMMACHINA_GRAPHQL_PLACE_LIMIT: '3'
		}).graphql;
		expect(graphql.placeLimit).toBe(1000);
		expect(graphql.placePageSize).toBe(200);
		expect(graphql.placePageLimit).toBe(10);
	});

	it('validates the server-fixed overall projection deadline', () => {
		expect(loadDeploymentConfig(baseEnvironment).graphql.projectionDeadlineMs).toBe(5000);
		expect(
			loadDeploymentConfig({
				...baseEnvironment,
				SEMMACHINA_GRAPHQL_PROJECTION_DEADLINE_MS: '30000'
			}).graphql.projectionDeadlineMs
		).toBe(30000);
		for (const value of ['999', '30001', '1.5']) {
			expect(() =>
				loadDeploymentConfig({
					...baseEnvironment,
					SEMMACHINA_GRAPHQL_PROJECTION_DEADLINE_MS: value
				})
			).toThrow();
		}
	});

	it('returns an explicit not-configured clock when every clock key is absent', () => {
		expect(loadDeploymentConfig(baseEnvironment).clock).toEqual({ state: 'not_configured' });
	});

	// spec: world-loading / Deterministic canonical entity ID derivation
	it('accepts one exact in-scope typed clock fact from server configuration', () => {
		const config = loadDeploymentConfig({
			...baseEnvironment,
			SEMMACHINA_CLOCK_ENTITY_ID: 'c360.local.bellweather.engine.campaign.main',
			SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
			SEMMACHINA_CLOCK_LABEL: 'Village time',
			SEMMACHINA_CLOCK_UNIT: 'minute',
			SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
		});
		expect(config.clock).toEqual({
			state: 'configured',
			entityId: 'c360.local.bellweather.engine.campaign.main',
			predicate: 'campaign.clock.current',
			label: 'Village time',
			unit: 'minute',
			valueType: 'number'
		});
	});

	it.each([
		['only entity', { SEMMACHINA_CLOCK_ENTITY_ID: 'c360.local.bellweather.engine.campaign.main' }],
		[
			'foreign entity',
			{
				SEMMACHINA_CLOCK_ENTITY_ID: 'other.local.bellweather.engine.campaign.main',
				SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
				SEMMACHINA_CLOCK_LABEL: 'Village time',
				SEMMACHINA_CLOCK_UNIT: 'minute',
				SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
			}
		],
		[
			'malformed predicate',
			{
				SEMMACHINA_CLOCK_ENTITY_ID: 'c360.local.bellweather.engine.campaign.main',
				SEMMACHINA_CLOCK_PREDICATE: 'clock',
				SEMMACHINA_CLOCK_LABEL: 'Village time',
				SEMMACHINA_CLOCK_UNIT: 'minute',
				SEMMACHINA_CLOCK_VALUE_TYPE: 'number'
			}
		],
		[
			'unknown value type',
			{
				SEMMACHINA_CLOCK_ENTITY_ID: 'c360.local.bellweather.engine.campaign.main',
				SEMMACHINA_CLOCK_PREDICATE: 'campaign.clock.current',
				SEMMACHINA_CLOCK_LABEL: 'Village time',
				SEMMACHINA_CLOCK_UNIT: 'minute',
				SEMMACHINA_CLOCK_VALUE_TYPE: 'timestamp'
			}
		]
	])('refuses partial or unsafe clock configuration: %s', (_name, clockEnvironment) => {
		expect(() => loadDeploymentConfig({ ...baseEnvironment, ...clockEnvironment })).toThrow();
	});
});
