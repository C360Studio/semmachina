import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { access, mkdtemp, readFile, rm } from 'node:fs/promises';
import http from 'node:http';
import https from 'node:https';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

import {
	cleanupOwnedProcessGroups,
	controlledTerminationSignals,
	coordinateControlledRun,
	DEFAULT_CONFIG_PATH,
	parseInstanceSurfaceConfig,
	requireProcessGroupSupport,
	sanitizeBrowserEnvironment,
	superviseOwnedStage,
	surfaceServerCommandArguments,
	useDetachedProcessGroup,
	watchOwnedProcess
} from './bellweather-surface-contract.mjs';
import { cert, key } from './tls-fixture.mjs';

const webRoot = path.dirname(path.dirname(fileURLToPath(import.meta.url)));
const repositoryRoot = path.dirname(webRoot);
const CREATOR_CREDENTIAL = 'warmup-proof-creator-credential';
const LOCATION_ID = 'c360.dep1.warmup.world.location.fete-green-place';
const LOCATION_LABEL = 'Bellweather Fete Green Place';

/**
 * Parse CLI arguments for the gateway warmup proof.
 *
 * @param {readonly string[]} arguments_
 * @returns {Readonly<{holdAt: 'handoff' | 'surface' | undefined}>}
 */
export function parseWarmupProofArguments(arguments_) {
	if (arguments_.length === 0) return Object.freeze({ holdAt: undefined });
	if (
		arguments_.length === 2 &&
		arguments_[0] === '--hold-at' &&
		(arguments_[1] === 'handoff' || arguments_[1] === 'surface')
	) {
		return Object.freeze({ holdAt: arguments_[1] });
	}
	throw new Error('unsupported gateway warmup proof arguments');
}

/**
 * Sanitize an operator environment for the action-free gateway warmup proof.
 * Reuses bellweather-surface-contract's browser sanitizer and additionally strips
 * every remaining SEMMACHINA_* override, any *_API_KEY variable, and HOST/PORT/ORIGIN
 * so operator auth-proxy tokens or provider keys never enter build, Go, or surface children.
 *
 * @param {Record<string, string | undefined>} environment
 * @param {readonly string[]} [requiredKeyEnvVars]
 * @returns {Record<string, string | undefined>}
 */
export function sanitizeWarmupEnvironment(environment, requiredKeyEnvVars = ['GEMINI_API_KEY']) {
	const base = sanitizeBrowserEnvironment(environment, requiredKeyEnvVars);
	/** @type {Record<string, string | undefined>} */
	const clean = Object.create(null);
	for (const [envKey, value] of Object.entries(base)) {
		if (
			envKey.startsWith('SEMMACHINA_') ||
			envKey.endsWith('_API_KEY') ||
			envKey === 'HOST' ||
			envKey === 'PORT' ||
			envKey === 'ORIGIN'
		) {
			continue;
		}
		clean[envKey] = value;
	}
	return clean;
}

/**
 * Construct sanitized child environments for the build, Go gateway harness, and SvelteKit surface.
 *
 * @param {Record<string, string | undefined>} environment
 * @param {{
 *   handoffPath: string,
 *   graphqlUrl: string,
 *   surfacePort: number,
 *   proxyPort: number,
 *   unusedPlayerPort: number,
 *   requiredKeyEnvVars?: readonly string[]
 * }} options
 */
export function buildWarmupChildEnvironments(environment, options) {
	const cleanEnv = sanitizeWarmupEnvironment(environment, options.requiredKeyEnvVars);
	const buildEnv = Object.assign(Object.create(null), cleanEnv);
	const goEnv = Object.assign(Object.create(null), cleanEnv, {
		SEMMACHINA_GATEWAY_WARMUP_HANDOFF_FILE: options.handoffPath
	});
	const origin = `https://127.0.0.1:${options.proxyPort}`;
	const surfaceEnv = Object.assign(Object.create(null), cleanEnv, {
		HOST: '127.0.0.1',
		PORT: String(options.surfacePort),
		ORIGIN: origin,
		SEMMACHINA_PROXY_HOST: `127.0.0.1:${options.proxyPort}`,
		SEMMACHINA_GRAPHQL_URL: options.graphqlUrl,
		SEMMACHINA_GRAPHQL_POSTURE: 'loopback',
		SEMMACHINA_WORLD_ORG: 'c360',
		SEMMACHINA_WORLD_PLATFORM: 'dep1',
		SEMMACHINA_WORLD_NAMESPACE: 'warmup',
		SEMMACHINA_WORLD_TEMPLATE: 'bellweather-maze',
		SEMMACHINA_PUBLIC_ORIGIN: origin,
		SEMMACHINA_TLS_POSTURE: 'trusted_loopback_proxy',
		SEMMACHINA_CREATOR_CREDENTIAL: CREATOR_CREDENTIAL,
		SEMMACHINA_PLAYER_BEARER: 'warmup-proof-local-player-bearer',
		SEMMACHINA_PLAYER_WS_URL: `ws://127.0.0.1:${options.unusedPlayerPort}/play`,
		SEMMACHINA_PLAYER_ID: 'c360.dep1.warmup.world.player.detective'
	});
	return Object.freeze({ cleanEnv, buildEnv, goEnv, surfaceEnv });
}

/** @returns {Promise<number>} */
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

/**
 * @param {number} upstreamPort
 * @param {number} proxyPort
 * @returns {https.Server}
 */
function createTlsProxy(upstreamPort, proxyPort) {
	const proxyHost = `127.0.0.1:${proxyPort}`;
	return https.createServer({ key, cert }, (incoming, outgoing) => {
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
}

/**
 * @param {https.Server} proxy
 * @param {number} proxyPort
 * @returns {Promise<void>}
 */
function listenTlsProxy(proxy, proxyPort) {
	return new Promise((resolve, reject) => {
		proxy.once('error', reject);
		proxy.listen(proxyPort, '127.0.0.1', () => resolve());
	});
}

/**
 * @typedef {{status: number | undefined, headers: http.IncomingHttpHeaders, text: string}} HttpsResponse
 */

/**
 * @param {number} proxyPort
 * @param {string} reqPath
 * @param {{method?: string, body?: unknown, origin?: boolean, cookie?: string}} [options]
 * @returns {Promise<HttpsResponse>}
 */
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

/**
 * @param {HttpsResponse} response
 * @param {string} name
 * @returns {string}
 */
function extractCookie(response, name) {
	const values = response.headers['set-cookie'] ?? [];
	const match = values.join(';').match(new RegExp(`${name}=[A-Za-z0-9_-]{43}`));
	assert.ok(match !== null, `missing ${name} cookie`);
	return match[0];
}

/**
 * @param {string} handoffPath
 * @param {() => boolean} isInterrupted
 * @param {number} [timeoutMs]
 * @returns {Promise<{graphql_url: string, control_url: string}>}
 */
async function waitForHandoff(handoffPath, isInterrupted, timeoutMs = 45_000) {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		if (isInterrupted()) throw new Error('gateway warmup proof interrupted');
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

/**
 * @param {number} proxyPort
 * @param {() => boolean} isInterrupted
 * @param {number} [timeoutMs]
 */
async function waitForSurfaceReady(proxyPort, isInterrupted, timeoutMs = 15_000) {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		if (isInterrupted()) throw new Error('gateway warmup proof interrupted');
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

/**
 * @param {string} controlUrl
 * @param {string} mode
 */
async function setGatewayMode(controlUrl, mode) {
	const response = await fetch(`${controlUrl}/mode`, {
		method: 'POST',
		body: mode,
		signal: AbortSignal.timeout(5_000)
	});
	assert.equal(
		response.status,
		204,
		`POST ${controlUrl}/mode (${mode}) returned ${response.status}`
	);
}

/** @param {https.Server | undefined} proxy */
async function closeProxyServer(proxy) {
	if (proxy === undefined) return;
	if (typeof proxy.closeAllConnections === 'function') {
		proxy.closeAllConnections();
	}
	await Promise.race([
		/** @type {Promise<void>} */ (
			new Promise((resolve) => {
				proxy.close(() => resolve());
			})
		),
		new Promise((resolve) => setTimeout(resolve, 2_000))
	]);
}

/**
 * @typedef {{
 *   pid?: number,
 *   exitCode: number | null,
 *   signalCode: NodeJS.Signals | null,
 *   stdout?: { on: (event: 'data', listener: (chunk: Buffer) => void) => unknown } | null,
 *   stderr?: { on: (event: 'data', listener: (chunk: Buffer) => void) => unknown } | null,
 *   kill: (signal?: NodeJS.Signals) => boolean,
 *   once: Function,
 *   off: Function
 * }} OwnedChildProcess
 */

/**
 * @typedef {{
 *   argv?: readonly string[],
 *   environment?: Record<string, string | undefined>,
 *   scrubProcessEnv?: boolean,
 *   readFile?: (filePath: string, encoding: 'utf8') => Promise<string>,
 *   access?: (filePath: string) => Promise<void>,
 *   mkdtemp?: (prefix: string) => Promise<string>,
 *   rm?: (targetPath: string, options: {recursive: boolean, force: boolean}) => Promise<void>,
 *   freePort?: () => Promise<number>,
 *   spawnProcess?: (
 *     command: string,
 *     args: readonly string[],
 *     options: {
 *       cwd: string,
 *       env: Record<string, string | undefined>,
 *       stdio: 'inherit' | ['ignore', 'pipe', 'pipe'],
 *       detached: boolean
 *     }
 *   ) => OwnedChildProcess,
 *   signalSource?: {
 *     once: (signal: NodeJS.Signals, listener: () => void) => unknown,
 *     off: (signal: NodeJS.Signals, listener: () => void) => unknown
 *   },
 *   cleanupGroups?: (children: readonly ReturnType<typeof watchOwnedProcess>[]) => Promise<void>,
 *   waitForHandoffFn?: (
 *     handoffPath: string,
 *     isInterrupted: () => boolean
 *   ) => Promise<{graphql_url: string, control_url: string}>,
 *   writeStdout?: (chunk: string) => unknown,
 *   writeStderr?: (chunk: string) => unknown
 * }} WarmupProofDependencies
 */

/** @param {WarmupProofDependencies} [dependencies] */
export async function runGatewayWarmupProof(dependencies = {}) {
	const { holdAt } = parseWarmupProofArguments(dependencies.argv ?? process.argv.slice(2));
	requireProcessGroupSupport();

	const readFileFn = dependencies.readFile ?? readFile;
	const accessFn = dependencies.access ?? access;
	const mkdtempFn = dependencies.mkdtemp ?? mkdtemp;
	const rmFn = dependencies.rm ?? rm;
	const freePortFn = dependencies.freePort ?? freeLoopbackPort;
	const spawnFn =
		dependencies.spawnProcess ??
		((command, args, options) =>
			/** @type {OwnedChildProcess} */ (/** @type {unknown} */ (spawn(command, args, options))));
	const cleanupGroupsFn = dependencies.cleanupGroups ?? cleanupOwnedProcessGroups;
	const waitForHandoffFn = dependencies.waitForHandoffFn ?? waitForHandoff;
	const writeStdout = dependencies.writeStdout ?? ((chunk) => process.stdout.write(chunk));
	const writeStderr = dependencies.writeStderr ?? ((chunk) => process.stderr.write(chunk));
	const sourceEnvironment = dependencies.environment ?? process.env;
	const scrubProcessEnv = dependencies.scrubProcessEnv ?? dependencies.environment === undefined;

	const defaultConfigPath = path.resolve(repositoryRoot, DEFAULT_CONFIG_PATH);
	const { requiredKeyEnvVars } = parseInstanceSurfaceConfig(
		await readFileFn(defaultConfigPath, 'utf8')
	);
	const cleanEnvironment = sanitizeWarmupEnvironment(sourceEnvironment, requiredKeyEnvVars);
	if (scrubProcessEnv) {
		for (const envKey of Object.keys(process.env)) {
			if (!Object.prototype.hasOwnProperty.call(cleanEnvironment, envKey)) {
				delete process.env[envKey];
			}
		}
	}

	const tempDir = await mkdtempFn(path.join(os.tmpdir(), 'semmachina-gateway-warmup-'));
	const handoffPath = path.join(tempDir, `handoff-${randomBytes(6).toString('hex')}.json`);
	const surfacePort = await freePortFn();
	const proxyPort = await freePortFn();
	const unusedPlayerPort = await freePortFn();

	const signals = controlledTerminationSignals(dependencies.signalSource ?? process);
	/** @type {ReturnType<typeof watchOwnedProcess>[]} */
	const owned = [];
	const detached = useDetachedProcessGroup();
	let cleanupStarted = false;
	let controlUrl = '';
	let goLogs = '';
	/** @type {https.Server | undefined} */
	let proxy;

	const assertCanStartOwned = () => {
		if (cleanupStarted || signals.isInterrupted()) {
			throw new Error('gateway warmup proof interrupted');
		}
	};

	/**
	 * Synchronously checks interruption/cleanup state immediately before spawning
	 * and registering an owned detached child process, leaving zero await boundaries
	 * between the guard, spawn(), and owned.push().
	 *
	 * @param {string} name
	 * @param {string} label
	 * @param {string} command
	 * @param {readonly string[]} args
	 * @param {{
	 *   cwd: string,
	 *   env: Record<string, string | undefined>,
	 *   stdio: 'inherit' | ['ignore', 'pipe', 'pipe']
	 * }} options
	 */
	const spawnOwned = (name, label, command, args, options) => {
		assertCanStartOwned();
		const child = spawnFn(command, args, { ...options, detached });
		const watched = watchOwnedProcess(name, label, child);
		owned.push(watched);
		return { child, watched };
	};

	try {
		await coordinateControlledRun(
			async () => {
				const initialEnvs = buildWarmupChildEnvironments(cleanEnvironment, {
					handoffPath,
					graphqlUrl: 'http://127.0.0.1:1/graphql',
					surfacePort,
					proxyPort,
					unusedPlayerPort,
					requiredKeyEnvVars
				});

				const npm = process.platform === 'win32' ? 'npm.cmd' : 'npm';
				const { watched: build } = spawnOwned('build', 'surface build', npm, ['run', 'build'], {
					cwd: webRoot,
					env: initialEnvs.buildEnv,
					stdio: 'inherit'
				});
				const { code: buildCode, signal: buildSignal } = await superviseOwnedStage(build.exit, []);
				if (buildCode !== 0) {
					throw new Error(`surface build failed (${buildCode ?? buildSignal})`);
				}
				assertCanStartOwned();

				await accessFn(path.join(webRoot, '.server-build/server.js'));

				const { child: goChild, watched: goProcess } = spawnOwned(
					'go_gateway',
					'Go gateway integration harness',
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
						env: initialEnvs.goEnv,
						stdio: ['ignore', 'pipe', 'pipe']
					}
				);
				goChild.stdout?.on('data', (/** @type {Buffer} */ chunk) => {
					goLogs += chunk.toString('utf8');
				});
				goChild.stderr?.on('data', (/** @type {Buffer} */ chunk) => {
					goLogs += chunk.toString('utf8');
				});

				const handoff = await superviseOwnedStage(
					waitForHandoffFn(handoffPath, () => cleanupStarted || signals.isInterrupted()),
					[goProcess]
				);
				assertCanStartOwned();
				controlUrl = handoff.control_url;
				writeStdout(
					`[gateway-warmup] handoff_ready ${JSON.stringify({
						go_pid: goProcess.child.pid,
						graphql_url: handoff.graphql_url,
						control_url: handoff.control_url
					})}\n`
				);
				if (holdAt === 'handoff') {
					await superviseOwnedStage(new Promise(() => undefined), [goProcess]);
				}

				const runtimeEnvs = buildWarmupChildEnvironments(cleanEnvironment, {
					handoffPath,
					graphqlUrl: handoff.graphql_url,
					surfacePort,
					proxyPort,
					unusedPlayerPort,
					requiredKeyEnvVars
				});
				const { watched: surface } = spawnOwned(
					'surface',
					'SvelteKit surface server',
					process.execPath,
					surfaceServerCommandArguments(),
					{
						cwd: webRoot,
						env: runtimeEnvs.surfaceEnv,
						stdio: 'inherit'
					}
				);
				assertCanStartOwned();
				proxy = createTlsProxy(surfacePort, proxyPort);
				await superviseOwnedStage(listenTlsProxy(proxy, proxyPort), [goProcess, surface]);
				if (cleanupStarted || signals.isInterrupted()) {
					await closeProxyServer(proxy);
					throw new Error('gateway warmup proof interrupted');
				}
				await superviseOwnedStage(
					waitForSurfaceReady(proxyPort, () => cleanupStarted || signals.isInterrupted()),
					[goProcess, surface]
				);
				assertCanStartOwned();
				writeStdout(
					`[gateway-warmup] surface_ready ${JSON.stringify({
						go_pid: goProcess.child.pid,
						surface_pid: surface.child.pid,
						surface_port: surfacePort,
						proxy_port: proxyPort,
						graphql_url: handoff.graphql_url,
						control_url: handoff.control_url
					})}\n`
				);
				if (holdAt === 'surface') {
					await superviseOwnedStage(new Promise(() => undefined), [goProcess, surface]);
				}

				await superviseOwnedStage(
					(async () => {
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
							const failure = await requestHttps(proxyPort, '/api/world', {
								cookie: sessionCookie
							});
							assert.equal(
								failure.status,
								502,
								`${permanentMode} expected 502, got ${failure.status} ${failure.text}`
							);
							assert.deepEqual(JSON.parse(failure.text), { error: { code: 'invalid_upstream' } });
							assert.ok(
								!failure.text.includes('canary'),
								`${permanentMode} leaked internal canary`
							);
						}

						await setGatewayMode(controlUrl, 'ready');
						const recovered = await requestHttps(proxyPort, '/api/world', {
							cookie: sessionCookie
						});
						assert.equal(
							recovered.status,
							200,
							`ready expected 200, got ${recovered.status} ${recovered.text}`
						);
						assert.deepEqual(JSON.parse(recovered.text), {
							places: [{ id: LOCATION_ID, label: LOCATION_LABEL, connections: [] }],
							clock: { state: 'not_configured' }
						});
					})(),
					[goProcess, surface]
				);

				const done = await fetch(`${controlUrl}/done`, {
					method: 'POST',
					signal: AbortSignal.timeout(5_000)
				});
				assert.equal(done.status, 204, `POST /done returned ${done.status}`);
				const { code: goExit, signal: goSignal } = await goProcess.exit;
				assert.equal(
					goExit,
					0,
					`Go gateway integration harness failed (code=${goExit} signal=${goSignal}):\n${goLogs}`
				);
				writeStdout(
					'OK: real SemEngine graph-gateway to /api/world warmup 503 and permanent 502 classification\n'
				);
			},
			async () => {
				cleanupStarted = true;
				const errors = [];
				if (controlUrl !== '') {
					await fetch(`${controlUrl}/done`, {
						method: 'POST',
						signal: AbortSignal.timeout(1_000)
					}).catch(() => undefined);
				}
				try {
					await closeProxyServer(proxy);
				} catch (error) {
					errors.push(error);
				}
				try {
					await cleanupGroupsFn([...owned].reverse());
				} catch (error) {
					errors.push(error);
				}
				try {
					await rmFn(tempDir, { recursive: true, force: true });
				} catch (error) {
					errors.push(error);
				}
				if (errors.length === 1) throw errors[0];
				if (errors.length > 1) {
					throw new AggregateError(errors, 'gateway warmup cleanup failed');
				}
			},
			signals.interruption
		);
	} catch (error) {
		if (goLogs !== '' && !signals.isInterrupted()) writeStderr(goLogs);
		throw error;
	} finally {
		signals.dispose();
	}
}

const isEntrypoint =
	process.argv[1] !== undefined &&
	pathToFileURL(path.resolve(process.argv[1])).href === import.meta.url;

if (isEntrypoint) {
	await runGatewayWarmupProof();
}
