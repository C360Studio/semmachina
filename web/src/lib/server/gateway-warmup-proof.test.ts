import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

import {
	buildWarmupChildEnvironments,
	parseWarmupProofArguments,
	sanitizeWarmupEnvironment
} from '../../../tests/prove-gateway-warmup.mjs';
import { loadDeploymentConfig } from './deployment-config';

const testDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(testDir, '../../../..');

describe('gateway warmup proof environment and contract', () => {
	// spec: world-graph-projection / Graph transport has one trusted server-only destination
	// spec: world-graph-projection / Transient index readiness has an accessible explicit retry
	it('strips operator SEMMACHINA overrides and provider keys from build, Go, and surface environments', () => {
		const operatorEnv: Record<string, string> = {
			PATH: '/usr/bin:/bin',
			HOME: '/tmp/home',
			HOST: '0.0.0.0',
			PORT: '9999',
			ORIGIN: 'https://operator.example',
			GEMINI_API_KEY: 'sentinel-gemini-provider-key',
			OPENAI_API_KEY: 'sentinel-openai-provider-key',
			CUSTOM_PROVIDER_TOKEN: 'sentinel-custom-provider-token',
			SEMMACHINA_GRAPHQL_URL: 'https://operator-proxy.example/graphql',
			SEMMACHINA_GRAPHQL_POSTURE: 'auth_proxy',
			SEMMACHINA_GRAPHQL_AUTH_TOKEN: 'operator-auth-proxy-token-1234567890',
			SEMMACHINA_PROXY_HOST: 'operator.example:443',
			SEMMACHINA_PUBLIC_ORIGIN: 'https://operator.example',
			SEMMACHINA_TLS_POSTURE: 'direct_tls',
			SEMMACHINA_CREATOR_CREDENTIAL: 'operator-creator-secret',
			SEMMACHINA_PLAYER_BEARER: 'operator-player-bearer',
			SEMMACHINA_PAID_SMOKE: '1',
			SEMMACHINA_SKIP_INTEGRATION: '1',
			SEMMACHINA_GATEWAY_WARMUP_HANDOFF_FILE: '/tmp/attacker-handoff.json',
			REAL_SURFACE_PREFLIGHT: '1'
		};

		const sentinels = [
			'sentinel-gemini-provider-key',
			'sentinel-openai-provider-key',
			'sentinel-custom-provider-token',
			'operator-auth-proxy-token-1234567890',
			'operator-creator-secret',
			'operator-player-bearer',
			'operator.example'
		];

		const envs = buildWarmupChildEnvironments(operatorEnv, {
			handoffPath: '/tmp/fixture-handoff.json',
			graphqlUrl: 'http://127.0.0.1:44102/graphql',
			surfacePort: 44173,
			proxyPort: 44181,
			unusedPlayerPort: 44199,
			requiredKeyEnvVars: ['GEMINI_API_KEY', 'CUSTOM_PROVIDER_TOKEN']
		});

		for (const [label, childEnv] of [
			['buildEnv', envs.buildEnv],
			['goEnv', envs.goEnv],
			['surfaceEnv', envs.surfaceEnv]
		] as const) {
			const serialized = JSON.stringify(childEnv);
			for (const sentinel of sentinels) {
				expect(serialized, `${label} leaked ${sentinel}`).not.toContain(sentinel);
			}
			expect(childEnv.GEMINI_API_KEY, `${label} kept GEMINI_API_KEY`).toBeUndefined();
			expect(childEnv.OPENAI_API_KEY, `${label} kept OPENAI_API_KEY`).toBeUndefined();
			expect(childEnv.CUSTOM_PROVIDER_TOKEN, `${label} kept CUSTOM_PROVIDER_TOKEN`).toBeUndefined();
			expect(
				childEnv.SEMMACHINA_GRAPHQL_AUTH_TOKEN,
				`${label} kept SEMMACHINA_GRAPHQL_AUTH_TOKEN`
			).toBeUndefined();
			expect(
				childEnv.SEMMACHINA_SKIP_INTEGRATION,
				`${label} kept SEMMACHINA_SKIP_INTEGRATION`
			).toBeUndefined();
			expect(childEnv.SEMMACHINA_PAID_SMOKE, `${label} kept SEMMACHINA_PAID_SMOKE`).toBeUndefined();
			expect(childEnv.PATH, `${label} lost PATH`).toBe('/usr/bin:/bin');
		}

		expect(
			Object.keys(envs.buildEnv).filter((key) => key.startsWith('SEMMACHINA_')),
			'buildEnv must carry no SEMMACHINA_* keys'
		).toEqual([]);
		expect(
			Object.keys(envs.goEnv).filter((key) => key.startsWith('SEMMACHINA_')),
			'goEnv must carry only SEMMACHINA_GATEWAY_WARMUP_HANDOFF_FILE'
		).toEqual(['SEMMACHINA_GATEWAY_WARMUP_HANDOFF_FILE']);
		expect(envs.goEnv.SEMMACHINA_GATEWAY_WARMUP_HANDOFF_FILE).toBe('/tmp/fixture-handoff.json');

		// Proves the loopback fixture passes deployment-config validation (which refuses
		// SEMMACHINA_GRAPHQL_AUTH_TOKEN when posture is loopback).
		const config = loadDeploymentConfig(envs.surfaceEnv);
		expect(config.graphql.posture).toBe('loopback');
		expect(config.graphql.endpoint).toBe('http://127.0.0.1:44102/graphql');

		// Negative control: leaking SEMMACHINA_GRAPHQL_AUTH_TOKEN into surfaceEnv fails loopback config.
		expect(() =>
			loadDeploymentConfig({
				...envs.surfaceEnv,
				SEMMACHINA_GRAPHQL_AUTH_TOKEN: operatorEnv.SEMMACHINA_GRAPHQL_AUTH_TOKEN
			})
		).toThrow();
	});

	// spec: world-graph-projection / Graph transport has one trusted server-only destination
	it('strips HOST, PORT, and ORIGIN from the base sanitized environment', () => {
		const clean = sanitizeWarmupEnvironment({
			PATH: '/usr/bin',
			HOST: '0.0.0.0',
			PORT: '8080',
			ORIGIN: 'https://evil.example',
			SEMMACHINA_CUSTOM_FLAG: '1'
		});
		expect(clean).toEqual({ PATH: '/usr/bin' });
	});

	// spec: world-graph-projection / Transient index readiness has an accessible explicit retry
	it('parses optional deterministic interruption hold points and rejects invalid arguments', () => {
		expect(parseWarmupProofArguments([])).toEqual({ holdAt: undefined });
		expect(parseWarmupProofArguments(['--hold-at', 'handoff'])).toEqual({ holdAt: 'handoff' });
		expect(parseWarmupProofArguments(['--hold-at', 'surface'])).toEqual({ holdAt: 'surface' });
		expect(() => parseWarmupProofArguments(['--hold-at', 'other'])).toThrow();
		expect(() => parseWarmupProofArguments(['--unknown'])).toThrow();
	});

	// spec: world-graph-projection / Graph transport has one trusted server-only destination
	it('keeps Taskfile smoke:surface:preflight free of an unsanitized frontend:build step', () => {
		const taskfile = readFileSync(path.join(repoRoot, 'Taskfile.yml'), 'utf8');
		const preflightSection = taskfile.slice(taskfile.indexOf('smoke:surface:preflight:'));
		expect(preflightSection).toContain('node web/tests/prove-gateway-warmup.mjs');
		expect(preflightSection).toContain(
			'exec node web/tests/run-bellweather-surface.mjs --preflight'
		);
		expect(preflightSection).not.toContain('frontend:build');
	});
});
