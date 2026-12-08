import { defineConfig } from '@playwright/test';

import {
	DEFAULT_BROWSER_TEST_MATCH,
	REAL_BROWSER_TEST_IGNORE
} from './tests/bellweather-surface-contract.mjs';

const runningInCI = Boolean(process.env.CI);

export default defineConfig({
	outputDir: 'test-results',
	preserveOutput: 'failures-only',
	reporter: runningInCI
		? [['line'], ['html', { open: 'never', outputFolder: 'playwright-report' }]]
		: 'line',
	use: {
		ignoreHTTPSErrors: true,
		screenshot: runningInCI ? 'only-on-failure' : 'off',
		trace: runningInCI ? 'retain-on-failure' : 'off'
	},
	webServer: [
		{ command: 'node tests/player-upstream.mjs', url: 'http://127.0.0.1:4180/health' },
		{
			command: 'npm run build && npm run start',
			url: 'http://127.0.0.1:4173',
			env: {
				HOST: '127.0.0.1',
				PORT: '4173',
				ORIGIN: 'https://127.0.0.1:4181',
				SEMMACHINA_GRAPHQL_URL: 'http://127.0.0.1:4180/graphql',
				SEMMACHINA_GRAPHQL_POSTURE: 'loopback',
				SEMMACHINA_WORLD_ORG: 'c360',
				SEMMACHINA_WORLD_PLATFORM: 'semmachina',
				SEMMACHINA_WORLD_NAMESPACE: 'bellweather',
				SEMMACHINA_WORLD_TEMPLATE: 'bellweather-maze',
				SEMMACHINA_PUBLIC_ORIGIN: 'https://127.0.0.1:4181',
				SEMMACHINA_TLS_POSTURE: 'trusted_loopback_proxy',
				SEMMACHINA_CREATOR_CREDENTIAL: 'creator-secret-that-is-long',
				SEMMACHINA_PLAYER_BEARER: 'player-bearer-that-is-distinct',
				SEMMACHINA_PLAYER_WS_URL: 'ws://127.0.0.1:4180/play',
				SEMMACHINA_PLAYER_ID: 'c360.semmachina.bellweather.world.player.detective'
			}
		}
	],
	testMatch: DEFAULT_BROWSER_TEST_MATCH,
	testIgnore: REAL_BROWSER_TEST_IGNORE
});
