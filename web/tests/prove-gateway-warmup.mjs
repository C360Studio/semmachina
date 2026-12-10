import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { access, mkdtemp, readFile, rm } from 'node:fs/promises';
import http from 'node:http';
import https from 'node:https';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { cert, key } from './tls-fixture.mjs';

const webRoot = path.dirname(path.dirname(fileURLToPath(import.meta.url)));
const repositoryRoot = path.dirname(webRoot);
const CREATOR_CREDENTIAL = 'warmup-proof-creator-credential';
const LOCATION_ID = 'c360.dep1.warmup.world.location.fete-green-place';
const LOCATION_LABEL = 'Bellweather Fete Green Place';

function freeLoopbackPort() {
	return new Promise((resolve, reject) => {
		const server = net.createServer();
		server.once('error', reject);
		server.listen(0, '127.0.0.1', () => {
			const address = server.address();
			const port = typeof address === 'object' && address !== null ? address.port : 0;
			server.close((error) => {
				if (error) reject(error);
				else resolve(port);
			});
		});
	});
}

function startTlsProxy(upstreamPort, proxyPort) {
	const proxyHost = `127.0.0.1:${proxyPort}`;
	const proxy = https.createServer({ key, cert }, (incoming, outgoing) => {
		const upstream = http.request(
			{
				host: '127.0.0.1',
				port: upstreamPort,
				method: incoming.method,
				path: incoming.url,
				headers: {
					...incoming.headers,
					host: proxyHost,
					'x-forwarded-proto': 'https'
				}
			},
			(response) => {
				outgoing.writeHead(response.statusCode ?? 502, response.headers);
				response.pipe(outgoing);
			}
		);
		upstream.on('error', () => {
			if (!outgoing.headersSent) outgoing.writeHead(502, { 'content-length': '0' });
			outgoing.end();
		});
		incoming.pipe(upstream);
	});
	return new Promise((resolve, reject) => {
		proxy.once('error', reject);
		proxy.listen(proxyPort, '127.0.0.1', () => resolve(proxy));
	});
}

function requestHttps(proxyPort, reqPath, options = {}) {
	const origin = `https://127.0.0.1:${proxyPort}`;
	const agent = new https.Agent({ rejectUnauthorized: false });
	return new Promise((resolve, reject) => {
		const body = options.body === undefined ? undefined : JSON.stringify(options.body);
		const request = https.request(
			{
				host: '127.0.0.1',
				port: proxyPort,
				path: reqPath,
				method: options.method ?? 'GET',
				agent,
				headers: {
					...(body === undefined
						? {}
						: {
								'content-type': 'application/json',
								'content-length': Buffer.byteLength(body)
							}),
					...(options.origin === true ? { origin } : {}),
					...(options.cookie === undefined ? {} : { cookie: options.cookie })
				}
			},
			(response) => {
				let text = '';
				response.setEncoding('utf8');
				response.on('data', (chunk) => {
					text += chunk;
				});
				response.on('end', () => {
					agent.destroy();
					resolve({ status: response.statusCode, headers: response.headers, text });
				});
			}
		);
		request.setTimeout(5_000, () => request.destroy(new Error(`request timeout for ${reqPath}`)));
		request.once('error', (error) => {
			agent.destroy();
			reject(error);
		});
		request.end(body);
	});
}

function extractCookie(response, name) {
	const values = response.headers['set-cookie'] ?? [];
	const match = values.join(';').match(new RegExp(`${name}=[A-Za-z0-9_-]{43}`));
	assert.ok(match !== null, `missing ${name} cookie`);
	return match[0];
}

async function waitForHandoff(handoffPath, goChild, timeoutMs = 45_000) {
	const deadline = Date.now() + timeoutMs;
	let exited = false;
	let exitCode = null;
	goChild.once('exit', (code) => {
		exited = true;
		exitCode = code;
	});
	while (Date.now() < deadline) {
		if (exited) {
			throw new Error(`Go gateway integration harness exited early with code ${exitCode}`);
		}
		try {
			const raw = await readFile(handoffPath, 'utf8');
			const parsed = JSON.parse(raw);
			if (typeof parsed.graphql_url === 'string' && typeof parsed.control_url === 'string') {
				return parsed;
			}
		} catch {
			// File is published atomically once graph-query + graph-gateway are ready.
		}
		await new Promise((resolve) => setTimeout(resolve, 100));
	}
	throw new Error('timed out waiting for Go gateway warmup handoff');
}

async function waitForSurfaceReady(proxyPort, surfaceChild, timeoutMs = 15_000) {
	const deadline = Date.now() + timeoutMs;
	let exited = false;
	surfaceChild.once('exit', () => {
		exited = true;
	});
	while (Date.now() < deadline) {
		if (exited) throw new Error('SvelteKit surface server exited before becoming ready');
		try {
			const probe = await requestHttps(proxyPort, '/api/world');
			if (probe.status === 401) return;
		} catch {
			// Surface is still starting up.
		}
		await new Promise((resolve) => setTimeout(resolve, 100));
	}
	throw new Error('timed out waiting for SvelteKit surface server');
}

async function setGatewayMode(controlUrl, mode) {
	const response = await fetch(`${controlUrl}/mode`, {
		method: 'POST',
		body: mode
	});
	assert.equal(
		response.status,
		204,
		`POST ${controlUrl}/mode (${mode}) returned ${response.status}`
	);
}

async function main() {
	await access(path.join(webRoot, '.server-build/server.js'));

	const tempDir = await mkdtemp(path.join(os.tmpdir(), 'semmachina-gateway-warmup-'));
	const handoffPath = path.join(tempDir, `handoff-${randomBytes(6).toString('hex')}.json`);
	const surfacePort = await freeLoopbackPort();
	const proxyPort = await freeLoopbackPort();
	const unusedPlayerPort = await freeLoopbackPort();

	const goChild = spawn(
		'go',
		[
			'test',
			'-tags=integration',
			'-count=1',
			'./cmd/bellweather-surface-stack',
			'-run',
			'^TestIntegration_ReadSurfaceGatewayIndexNotReadyAndPermanentRefusals$'
		],
		{
			cwd: repositoryRoot,
			env: { ...process.env, SEMMACHINA_GATEWAY_WARMUP_HANDOFF_FILE: handoffPath },
			stdio: ['ignore', 'pipe', 'pipe']
		}
	);
	let goLogs = '';
	goChild.stdout.on('data', (chunk) => {
		goLogs += chunk.toString('utf8');
	});
	goChild.stderr.on('data', (chunk) => {
		goLogs += chunk.toString('utf8');
	});

	let controlUrl = '';
	let surfaceChild;
	let proxy;
	try {
		const handoff = await waitForHandoff(handoffPath, goChild);
		controlUrl = handoff.control_url;

		const origin = `https://127.0.0.1:${proxyPort}`;
		surfaceChild = spawn(process.execPath, [path.join(webRoot, '.server-build/server.js')], {
			cwd: webRoot,
			env: {
				...process.env,
				HOST: '127.0.0.1',
				PORT: String(surfacePort),
				ORIGIN: origin,
				SEMMACHINA_PROXY_HOST: `127.0.0.1:${proxyPort}`,
				SEMMACHINA_GRAPHQL_URL: handoff.graphql_url,
				SEMMACHINA_GRAPHQL_POSTURE: 'loopback',
				SEMMACHINA_WORLD_ORG: 'c360',
				SEMMACHINA_WORLD_PLATFORM: 'dep1',
				SEMMACHINA_WORLD_NAMESPACE: 'warmup',
				SEMMACHINA_WORLD_TEMPLATE: 'bellweather-maze',
				SEMMACHINA_PUBLIC_ORIGIN: origin,
				SEMMACHINA_TLS_POSTURE: 'trusted_loopback_proxy',
				SEMMACHINA_CREATOR_CREDENTIAL: CREATOR_CREDENTIAL,
				SEMMACHINA_PLAYER_BEARER: 'warmup-proof-local-player-bearer',
				SEMMACHINA_PLAYER_WS_URL: `ws://127.0.0.1:${unusedPlayerPort}/play`,
				SEMMACHINA_PLAYER_ID: 'c360.dep1.warmup.world.player.detective'
			},
			stdio: 'inherit'
		});
		proxy = await startTlsProxy(surfacePort, proxyPort);
		await waitForSurfaceReady(proxyPort, surfaceChild);

		const preauth = await requestHttps(proxyPort, '/api/auth/preauth', {
			method: 'POST',
			origin: true
		});
		assert.equal(preauth.status, 200, `preauth failed: ${preauth.status}`);
		const csrf = JSON.parse(preauth.text)?.csrf;
		assert.equal(typeof csrf, 'string', 'preauth response missing csrf');
		const login = await requestHttps(proxyPort, '/api/auth/login', {
			method: 'POST',
			origin: true,
			cookie: extractCookie(preauth, '__Host-semmachina_preauth'),
			body: { credential: CREATOR_CREDENTIAL, csrf }
		});
		assert.equal(login.status, 200, `login failed: ${login.status}`);
		const sessionCookie = extractCookie(login, '__Host-semmachina_session');

		await setGatewayMode(controlUrl, 'index_not_ready');
		const warmup = await requestHttps(proxyPort, '/api/world', { cookie: sessionCookie });
		assert.equal(
			warmup.status,
			503,
			`index_not_ready expected 503, got ${warmup.status} ${warmup.text}`
		);
		assert.deepEqual(JSON.parse(warmup.text), { error: { code: 'index_not_ready' } });

		for (const permanentMode of ['invalid_request', 'internal', 'fatal']) {
			await setGatewayMode(controlUrl, permanentMode);
			const failure = await requestHttps(proxyPort, '/api/world', { cookie: sessionCookie });
			assert.equal(
				failure.status,
				502,
				`${permanentMode} expected 502, got ${failure.status} ${failure.text}`
			);
			assert.deepEqual(JSON.parse(failure.text), { error: { code: 'invalid_upstream' } });
			assert.ok(!failure.text.includes('canary'), `${permanentMode} leaked internal canary`);
		}

		await setGatewayMode(controlUrl, 'ready');
		const recovered = await requestHttps(proxyPort, '/api/world', { cookie: sessionCookie });
		assert.equal(
			recovered.status,
			200,
			`ready expected 200, got ${recovered.status} ${recovered.text}`
		);
		assert.deepEqual(JSON.parse(recovered.text), {
			places: [{ id: LOCATION_ID, label: LOCATION_LABEL, connections: [] }],
			clock: { state: 'not_configured' }
		});

		const done = await fetch(`${controlUrl}/done`, { method: 'POST' });
		assert.equal(done.status, 204, `POST /done returned ${done.status}`);
		const goExit = await new Promise((resolve) => goChild.once('exit', resolve));
		assert.equal(goExit, 0, `Go gateway integration harness failed:\n${goLogs}`);
		process.stdout.write(
			'OK: real SemEngine graph-gateway to /api/world warmup 503 and permanent 502 classification\n'
		);
	} catch (error) {
		if (goLogs !== '') process.stderr.write(goLogs);
		throw error;
	} finally {
		if (controlUrl !== '') {
			await fetch(`${controlUrl}/done`, { method: 'POST' }).catch(() => undefined);
		}
		if (proxy !== undefined) {
			await new Promise((resolve) => proxy.close(() => resolve()));
		}
		if (surfaceChild !== undefined && !surfaceChild.killed) {
			surfaceChild.kill('SIGTERM');
		}
		if (!goChild.killed) {
			goChild.kill('SIGTERM');
		}
		await rm(tempDir, { recursive: true, force: true });
	}
}

await main();
