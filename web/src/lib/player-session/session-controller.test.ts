import { describe, expect, it, vi } from 'vitest';

import type { SessionState } from './session-machine';
import {
	createInMemoryLockManager,
	createSessionController,
	createStorageLockManager,
	type LockManagerLike,
	type StorageLike
} from './session-controller';
import type { WebSocketLike } from './player-socket';

const response = (status: number, body: unknown) =>
	new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });
const PREAUTH_CSRF = 'p'.repeat(43);
const SESSION_CSRF = 's'.repeat(43);

function setup(
	fetchImpl: typeof fetch,
	options?: {
		readonly origin?: string;
		readonly locks?: LockManagerLike;
		readonly useDefaultLocks?: boolean;
	}
) {
	const sockets: WebSocketLike[] = [];
	const controller = createSessionController({
		origin: options?.origin ?? 'https://play.example.test/path?q=1',
		fetch: fetchImpl,
		...(options?.useDefaultLocks ? {} : { locks: options?.locks ?? createInMemoryLockManager() }),
		createWebSocket: () => {
			const socket = {
				readyState: 0,
				onopen: null,
				onclose: null,
				onerror: null,
				onmessage: null,
				send: vi.fn(),
				close: vi.fn()
			} satisfies WebSocketLike;
			sockets.push(socket);
			return socket;
		}
	});
	return { controller, sockets };
}

describe('session controller', () => {
	it('publishes the reduced authenticating state before exact two-step authentication', async () => {
		const calls: Array<{ input: RequestInfo | URL; init?: RequestInit }> = [];
		let observed: SessionState | undefined;
		const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			calls.push({ input, init });
			expect(observed?.tag).toBe('authenticating');
			return calls.length === 1
				? response(200, { csrf: PREAUTH_CSRF })
				: response(200, { csrf: SESSION_CSRF });
		}) as unknown as typeof fetch;
		const { controller, sockets } = setup(fetchImpl);
		controller.subscribe((state) => {
			observed = state;
		});
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'creator-secret' });
		await vi.waitFor(() => expect(sockets).toHaveLength(1));
		expect(calls.map(({ input }) => input)).toEqual([
			'https://play.example.test/api/auth/preauth',
			'https://play.example.test/api/auth/login'
		]);
		for (const { init } of calls) {
			expect(init).toMatchObject({
				method: 'POST',
				credentials: 'same-origin',
				cache: 'no-store',
				redirect: 'error'
			});
			expect(init?.signal).toBeInstanceOf(AbortSignal);
		}
		expect(calls[0].init?.headers).toBeUndefined();
		expect(calls[0].init?.body).toBeUndefined();
		expect(calls[1].init?.headers).toEqual({ 'content-type': 'application/json' });
		expect(JSON.parse(calls[1].init?.body as string)).toEqual({
			credential: 'creator-secret',
			csrf: PREAUTH_CSRF
		});
		expect(controller.getState()).toMatchObject({
			tag: 'connecting',
			authenticationGeneration: 1,
			sessionCsrf: SESSION_CSRF
		});
	});

	it.each([
		['status', async () => response(401, { csrf: 'no' })],
		['shape', async () => response(200, { csrf: PREAUTH_CSRF, extra: true })],
		['empty', async () => response(200, { csrf: '' })],
		['short', async () => response(200, { csrf: 'a'.repeat(42) })],
		['long', async () => response(200, { csrf: 'a'.repeat(44) })],
		['whitespace', async () => response(200, { csrf: `${'a'.repeat(42)} ` })],
		['punctuation', async () => response(200, { csrf: `${'a'.repeat(42)}!` })],
		['unicode', async () => response(200, { csrf: `${'a'.repeat(42)}é` })],
		[
			'network',
			async () => {
				throw new Error('offline');
			}
		]
	])(
		'turns non-abort %s failure into an indistinguishable refusal',
		async (_name, implementation) => {
			const { controller } = setup(vi.fn(implementation) as unknown as typeof fetch);
			controller.dispatch({ type: 'AuthenticateRequested', credential: 'bad' });
			await vi.waitFor(() => expect(controller.getState().tag).toBe('signed_out'));
			expect(controller.getState()).toMatchObject({
				authenticationRefusal: { code: 'authentication_refused', message: 'Authentication refused' }
			});
		}
	);

	it('aborts only the matching authentication and still emits a late canceled success when fetch ignores abort', async () => {
		let resolvePreauth!: (value: Response) => void;
		const signalStates: boolean[] = [];
		const fetchMock = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
			signalStates.push(init?.signal?.aborted ?? false);
			if (signalStates.length === 1)
				return new Promise<Response>((resolve) => {
					resolvePreauth = resolve;
				});
			return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
		});
		const fetchImpl = fetchMock as unknown as typeof fetch;
		const { controller } = setup(fetchImpl);
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		controller.dispatch({ type: 'LogoutRequested' });
		resolvePreauth(response(200, { csrf: PREAUTH_CSRF }));
		await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalledTimes(3));
		expect((fetchMock.mock.calls[0][1] as RequestInit).signal?.aborted).toBe(true);
		expect(fetchMock.mock.calls[2][0]).toBe('https://play.example.test/api/auth/logout');
	});

	it('executes every logout independently even when the first returns 401', async () => {
		const logoutTokens: string[] = [];
		const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			if (String(input).endsWith('/preauth')) return response(200, { csrf: PREAUTH_CSRF });
			if (String(input).endsWith('/login')) return response(200, { csrf: SESSION_CSRF });
			logoutTokens.push((init?.headers as Record<string, string>)['x-csrf-token']);
			return response(logoutTokens.length === 1 ? 401 : 204, {});
		});
		const fetchImpl = fetchMock as unknown as typeof fetch;
		const { controller } = setup(fetchImpl);
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'first' });
		await vi.waitFor(() => expect(controller.getState().tag).toBe('connecting'));
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'ignored' });
		controller.dispatch({
			type: 'Authenticated',
			authenticationGeneration: 0,
			sessionCsrf: 'stale'
		});
		await vi.waitFor(() => expect(logoutTokens).toEqual([SESSION_CSRF, 'stale']));
		for (const call of fetchMock.mock.calls.slice(-2)) {
			expect(call[1]).toMatchObject({
				method: 'POST',
				credentials: 'same-origin',
				cache: 'no-store',
				redirect: 'error',
				headers: { 'x-csrf-token': expect.any(String) }
			});
			expect(call[1]?.body).toBeUndefined();
		}
	});

	it('serializes reentrant dispatch and provides immediate, causal, idempotent subscriptions', () => {
		const { controller } = setup(vi.fn() as unknown as typeof fetch);
		const seen: string[] = [];
		const unsubscribe = controller.subscribe((state) => {
			seen.push(state.tag);
			if (state.tag === 'authenticating') controller.dispatch({ type: 'LogoutRequested' });
		});
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		expect(seen).toEqual(['signed_out', 'authenticating', 'signed_out']);
		unsubscribe();
		unsubscribe();
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'again' });
		expect(seen).toHaveLength(3);
	});

	it('stops a subscriber snapshot immediately when an earlier subscriber destroys', () => {
		const { controller } = setup(vi.fn() as unknown as typeof fetch);
		const first: string[] = [];
		const second: string[] = [];
		controller.subscribe((state) => {
			first.push(state.tag);
			if (state.tag === 'authenticating') controller.destroy();
		});
		controller.subscribe((state) => second.push(state.tag));
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		expect(first).toEqual(['signed_out', 'authenticating']);
		expect(second).toEqual(['signed_out']);
	});

	it('contains a throwing initial subscriber and removes its inaccessible registration', () => {
		const { controller } = setup(
			vi.fn(() => new Promise<Response>(() => undefined)) as unknown as typeof fetch
		);
		let failedCalls = 0;
		expect(() =>
			controller.subscribe(() => {
				failedCalls += 1;
				throw new Error('subscriber failed');
			})
		).not.toThrow();
		const healthy: string[] = [];
		controller.subscribe((state) => healthy.push(state.tag));
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		expect(failedCalls).toBe(1);
		expect(healthy).toEqual(['signed_out', 'authenticating']);
	});

	it('destroy aborts auth, closes the socket, clears subscribers, and makes dispatch a no-op', async () => {
		let signal: AbortSignal | undefined;
		const fetchImpl = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
			signal = init?.signal ?? undefined;
			return new Promise<Response>(() => undefined);
		}) as unknown as typeof fetch;
		const { controller, sockets } = setup(fetchImpl);
		let calls = 0;
		controller.subscribe(() => {
			calls += 1;
		});
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		controller.destroy();
		expect(signal?.aborted).toBe(true);
		const before = controller.getState();
		controller.dispatch({
			type: 'AuthenticationRefused',
			authenticationGeneration: 1,
			refusal: { code: 'authentication_refused', message: 'Authentication refused' }
		});
		expect(controller.getState()).toBe(before);
		expect(calls).toBe(2);
		expect(sockets).toHaveLength(0);
	});

	it('closes an established socket on destroy', async () => {
		const fetchImpl = vi
			.fn()
			.mockResolvedValueOnce(response(200, { csrf: PREAUTH_CSRF }))
			.mockResolvedValueOnce(response(200, { csrf: SESSION_CSRF })) as unknown as typeof fetch;
		const { controller, sockets } = setup(fetchImpl);
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		await vi.waitFor(() => expect(sockets).toHaveLength(1));
		controller.destroy();
		expect(sockets[0].close).toHaveBeenCalledOnce();
	});

	it('logs out a session minted after destroy when fetch ignores abort', async () => {
		let resolvePreauth!: (value: Response) => void;
		const logoutTokens: string[] = [];
		const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
			if (String(input).endsWith('/preauth')) {
				return new Promise<Response>((resolve) => {
					resolvePreauth = resolve;
				});
			}
			if (String(input).endsWith('/login'))
				return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
			logoutTokens.push((init?.headers as Record<string, string>)['x-csrf-token']);
			return Promise.resolve(response(401, {}));
		});
		const { controller, sockets } = setup(fetchMock as unknown as typeof fetch);
		const states: string[] = [];
		controller.subscribe((state) => states.push(state.tag));
		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		controller.destroy();
		resolvePreauth(response(200, { csrf: PREAUTH_CSRF }));
		await vi.waitFor(() => expect(logoutTokens).toEqual([SESSION_CSRF]));
		expect(fetchMock.mock.calls[2][1]).toMatchObject({
			method: 'POST',
			credentials: 'same-origin',
			cache: 'no-store',
			redirect: 'error',
			headers: { 'x-csrf-token': SESSION_CSRF }
		});
		expect(controller.getState().tag).toBe('authenticating');
		expect(states).toEqual(['signed_out', 'authenticating']);
		expect(sockets).toHaveLength(0);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('orders the next login after a delayed logout 204 settles while keeping immediate signed_out teardown', async () => {
		const SECOND_SESSION_CSRF = 't'.repeat(43);
		let resolveLogout!: (value: Response) => void;
		const sequence: string[] = [];
		let loginAttempt = 0;
		const fetchMock = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				sequence.push('preauth');
				return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			}
			if (url.endsWith('/login')) {
				loginAttempt += 1;
				sequence.push(`login:${loginAttempt}`);
				return Promise.resolve(
					response(200, { csrf: loginAttempt === 1 ? SESSION_CSRF : SECOND_SESSION_CSRF })
				);
			}
			sequence.push('logout:start');
			return new Promise<Response>((resolve) => {
				resolveLogout = (value) => {
					sequence.push('logout:settled');
					resolve(value);
				};
			});
		});
		const { controller, sockets } = setup(fetchMock as unknown as typeof fetch);

		controller.dispatch({ type: 'AuthenticateRequested', credential: 'first' });
		await vi.waitFor(() => expect(controller.getState().tag).toBe('connecting'));
		expect(sockets).toHaveLength(1);

		controller.dispatch({ type: 'LogoutRequested' });
		expect(controller.getState().tag).toBe('signed_out');
		expect(sockets[0].close).toHaveBeenCalledOnce();

		controller.dispatch({ type: 'AuthenticateRequested', credential: 'second' });
		expect(controller.getState().tag).toBe('authenticating');
		await Promise.resolve();
		await Promise.resolve();
		expect(sequence).toEqual(['preauth', 'login:1', 'logout:start']);

		resolveLogout(new Response(null, { status: 204 }));
		await vi.waitFor(() =>
			expect(controller.getState()).toMatchObject({
				tag: 'connecting',
				authenticationGeneration: 2,
				sessionCsrf: SECOND_SESSION_CSRF
			})
		);
		expect(sequence).toEqual([
			'preauth',
			'login:1',
			'logout:start',
			'logout:settled',
			'preauth',
			'login:2'
		]);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('proceeds with the next login cleanly after a delayed logout rejects with a network error', async () => {
		const SECOND_SESSION_CSRF = 'u'.repeat(43);
		let rejectLogout!: (reason: Error) => void;
		const sequence: string[] = [];
		let loginAttempt = 0;
		const fetchMock = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				sequence.push('preauth');
				return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			}
			if (url.endsWith('/login')) {
				loginAttempt += 1;
				sequence.push(`login:${loginAttempt}`);
				return Promise.resolve(
					response(200, { csrf: loginAttempt === 1 ? SESSION_CSRF : SECOND_SESSION_CSRF })
				);
			}
			sequence.push('logout:start');
			return new Promise<Response>((_resolve, reject) => {
				rejectLogout = (error) => {
					sequence.push('logout:failed');
					reject(error);
				};
			});
		});
		const { controller } = setup(fetchMock as unknown as typeof fetch);

		controller.dispatch({ type: 'AuthenticateRequested', credential: 'first' });
		await vi.waitFor(() => expect(controller.getState().tag).toBe('connecting'));

		controller.dispatch({ type: 'LogoutRequested' });
		expect(controller.getState().tag).toBe('signed_out');

		controller.dispatch({ type: 'AuthenticateRequested', credential: 'second' });
		await Promise.resolve();
		await Promise.resolve();
		expect(sequence).toEqual(['preauth', 'login:1', 'logout:start']);

		rejectLogout(new Error('offline'));
		await vi.waitFor(() =>
			expect(controller.getState()).toMatchObject({
				tag: 'connecting',
				authenticationGeneration: 2,
				sessionCsrf: SECOND_SESSION_CSRF
			})
		);
		expect(sequence).toEqual([
			'preauth',
			'login:1',
			'logout:start',
			'logout:failed',
			'preauth',
			'login:2'
		]);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('waits for all queued logouts before login and serializes a logout enqueued during preauth after login completes', async () => {
		const SECOND_SESSION_CSRF = 'v'.repeat(43);
		const logoutResolvers: Array<(value: Response) => void> = [];
		let resolveSecondPreauth!: (value: Response) => void;
		let preauthCalls = 0;
		let loginCalls = 0;
		const sequence: string[] = [];
		const fetchMock = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				preauthCalls += 1;
				sequence.push(`preauth:${preauthCalls}`);
				if (preauthCalls === 1) return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
				return new Promise<Response>((resolve) => {
					resolveSecondPreauth = resolve;
				});
			}
			if (url.endsWith('/login')) {
				loginCalls += 1;
				sequence.push(`login:${loginCalls}`);
				return Promise.resolve(
					response(200, { csrf: loginCalls === 1 ? SESSION_CSRF : SECOND_SESSION_CSRF })
				);
			}
			const index = logoutResolvers.length + 1;
			sequence.push(`logout:${index}:start`);
			return new Promise<Response>((resolve) => {
				logoutResolvers.push((value) => {
					sequence.push(`logout:${index}:settled`);
					resolve(value);
				});
			});
		});
		const { controller } = setup(fetchMock as unknown as typeof fetch);

		controller.dispatch({ type: 'AuthenticateRequested', credential: 'first' });
		await vi.waitFor(() => expect(controller.getState().tag).toBe('connecting'));

		// Stale Authenticated queues two concurrent shared Logout locks and returns to signed_out.
		controller.dispatch({
			type: 'Authenticated',
			authenticationGeneration: 0,
			sessionCsrf: 'stale-csrf'
		});
		expect(controller.getState().tag).toBe('signed_out');
		expect(logoutResolvers).toHaveLength(2);

		controller.dispatch({ type: 'AuthenticateRequested', credential: 'second' });
		await Promise.resolve();
		expect(preauthCalls).toBe(1);

		// Resolving only the first shared logout keeps the exclusive login waiting.
		logoutResolvers[0](new Response(null, { status: 401 }));
		await Promise.resolve();
		await Promise.resolve();
		expect(preauthCalls).toBe(1);

		// Resolving the second shared logout grants the exclusive lock to preauth+login.
		logoutResolvers[1](new Response(null, { status: 204 }));
		await vi.waitFor(() => expect(preauthCalls).toBe(2));

		// A third logout enqueued while preauth holds the exclusive lock must queue
		// behind login so login completes atomically before logout:3 fires.
		controller.dispatch({
			type: 'Authenticated',
			authenticationGeneration: 0,
			sessionCsrf: 'late-stale-csrf'
		});
		expect(logoutResolvers).toHaveLength(2);
		resolveSecondPreauth(response(200, { csrf: PREAUTH_CSRF }));
		await vi.waitFor(() =>
			expect(controller.getState()).toMatchObject({
				tag: 'connecting',
				authenticationGeneration: 2,
				sessionCsrf: SECOND_SESSION_CSRF
			})
		);
		await vi.waitFor(() => expect(logoutResolvers).toHaveLength(3));
		logoutResolvers[2](new Response(null, { status: 401 }));
		await Promise.resolve();
		expect(sequence).toEqual([
			'preauth:1',
			'login:1',
			'logout:1:start',
			'logout:2:start',
			'logout:1:settled',
			'logout:2:settled',
			'preauth:2',
			'login:2',
			'logout:3:start',
			'logout:3:settled'
		]);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('aborts cleanly without firing preauth/login or dispatching when destroyed or canceled while waiting on logout', async () => {
		let resolveLogout!: (value: Response) => void;
		const calls: string[] = [];
		const fetchMock = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			calls.push(new URL(url).pathname);
			if (url.endsWith('/preauth')) return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			if (url.endsWith('/login')) return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
			return new Promise<Response>((resolve) => {
				resolveLogout = resolve;
			});
		});

		// Case 1: destroy() while waiting on pending logout.
		const first = setup(fetchMock as unknown as typeof fetch);
		const firstStates: string[] = [];
		first.controller.subscribe((state) => firstStates.push(state.tag));
		first.controller.dispatch({ type: 'AuthenticateRequested', credential: 'one' });
		await vi.waitFor(() => expect(first.controller.getState().tag).toBe('connecting'));
		first.controller.dispatch({ type: 'LogoutRequested' });
		first.controller.dispatch({ type: 'AuthenticateRequested', credential: 'two' });
		first.controller.destroy();

		resolveLogout(new Response(null, { status: 204 }));
		await Promise.resolve();
		await Promise.resolve();
		expect(calls).toEqual(['/api/auth/preauth', '/api/auth/login', '/api/auth/logout']);
		expect(firstStates).toEqual([
			'signed_out',
			'authenticating',
			'connecting',
			'signed_out',
			'authenticating'
		]);

		// Case 2: CancelAuthentication (LogoutRequested while authenticating) while waiting on pending logout.
		calls.length = 0;
		const second = setup(fetchMock as unknown as typeof fetch);
		second.controller.dispatch({ type: 'AuthenticateRequested', credential: 'one' });
		await vi.waitFor(() => expect(second.controller.getState().tag).toBe('connecting'));
		second.controller.dispatch({ type: 'LogoutRequested' });
		second.controller.dispatch({ type: 'AuthenticateRequested', credential: 'two' });
		second.controller.dispatch({ type: 'LogoutRequested' });
		const canceledState = second.controller.getState();
		expect(canceledState.tag).toBe('signed_out');
		if (canceledState.tag === 'signed_out') {
			expect(canceledState.authenticationRefusal).toBeUndefined();
		}

		resolveLogout(new Response(null, { status: 204 }));
		await Promise.resolve();
		await Promise.resolve();
		expect(calls).toEqual(['/api/auth/preauth', '/api/auth/login', '/api/auth/logout']);
		expect(second.controller.getState()).toMatchObject({ tag: 'signed_out' });
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('orders Controller B login after Controller A delayed logout across two separate controllers on the same origin', async () => {
		const SECOND_SESSION_CSRF = 'w'.repeat(43);
		const sharedOrigin = 'https://cross-tab-default.example.test';
		let resolveLogoutA!: (value: Response) => void;
		const sequence: string[] = [];

		const fetchA = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				sequence.push('A:preauth');
				return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			}
			if (url.endsWith('/login')) {
				sequence.push('A:login');
				return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
			}
			sequence.push('A:logout:start');
			return new Promise<Response>((resolve) => {
				resolveLogoutA = (value) => {
					sequence.push('A:logout:settled');
					resolve(value);
				};
			});
		});

		const fetchB = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				sequence.push('B:preauth');
				return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			}
			sequence.push('B:login');
			return Promise.resolve(response(200, { csrf: SECOND_SESSION_CSRF }));
		});

		// Omit locks so both controllers exercise the default origin-wide lock resolution.
		const tabA = setup(fetchA as unknown as typeof fetch, {
			origin: `${sharedOrigin}/play`,
			useDefaultLocks: true
		});
		const tabB = setup(fetchB as unknown as typeof fetch, {
			origin: `${sharedOrigin}/creator`,
			useDefaultLocks: true
		});

		tabA.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret-a' });
		await vi.waitFor(() => expect(tabA.controller.getState().tag).toBe('connecting'));

		tabA.controller.dispatch({ type: 'LogoutRequested' });
		expect(tabA.controller.getState().tag).toBe('signed_out');

		tabB.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret-b' });
		expect(tabB.controller.getState().tag).toBe('authenticating');
		await Promise.resolve();
		await Promise.resolve();
		expect(sequence).toEqual(['A:preauth', 'A:login', 'A:logout:start']);

		resolveLogoutA(new Response(null, { status: 204 }));
		await vi.waitFor(() =>
			expect(tabB.controller.getState()).toMatchObject({
				tag: 'connecting',
				authenticationGeneration: 1,
				sessionCsrf: SECOND_SESSION_CSRF
			})
		);
		expect(sequence).toEqual([
			'A:preauth',
			'A:login',
			'A:logout:start',
			'A:logout:settled',
			'B:preauth',
			'B:login'
		]);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('handles failed logout on Controller A and destroy/cancel on Controller B across shared origin locks', async () => {
		const SECOND_SESSION_CSRF = 'x'.repeat(43);
		const sharedLocks = createInMemoryLockManager();
		let rejectLogoutA!: (reason: Error) => void;
		const sequence: string[] = [];

		const fetchA = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			if (url.endsWith('/login')) return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
			sequence.push('A:logout:start');
			return new Promise<Response>((_resolve, reject) => {
				rejectLogoutA = (error) => {
					sequence.push('A:logout:failed');
					reject(error);
				};
			});
		});

		const fetchB = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				sequence.push('B:preauth');
				return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			}
			sequence.push('B:login');
			return Promise.resolve(response(200, { csrf: SECOND_SESSION_CSRF }));
		});

		const tabA = setup(fetchA as unknown as typeof fetch, { locks: sharedLocks });
		const tabB = setup(fetchB as unknown as typeof fetch, { locks: sharedLocks });
		const tabC = setup(fetchB as unknown as typeof fetch, { locks: sharedLocks });

		tabA.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret-a' });
		await vi.waitFor(() => expect(tabA.controller.getState().tag).toBe('connecting'));
		tabA.controller.dispatch({ type: 'LogoutRequested' });

		// Controller B queues behind Controller A's logout, then is destroyed before logout settles.
		tabB.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret-b' });
		tabB.controller.destroy();

		// Controller C queues behind Controller A's logout and stays active.
		tabC.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret-c' });
		await Promise.resolve();
		expect(sequence).toEqual(['A:logout:start']);

		rejectLogoutA(new Error('network_lost'));
		await vi.waitFor(() =>
			expect(tabC.controller.getState()).toMatchObject({
				tag: 'connecting',
				sessionCsrf: SECOND_SESSION_CSRF
			})
		);
		expect(sequence).toEqual(['A:logout:start', 'A:logout:failed', 'B:preauth', 'B:login']);
		expect(tabB.controller.getState().tag).toBe('authenticating');
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('requests the Web Locks API with exact shared/exclusive modes and never calls locks.request for a pre-aborted signal', async () => {
		const recorded: Array<{ name: string; mode: string; hasSignal: boolean }> = [];
		const backing = createInMemoryLockManager();
		const spyLocks: LockManagerLike = {
			request(name, options, callback) {
				recorded.push({ name, mode: options.mode, hasSignal: options.signal !== undefined });
				return backing.request(name, options, callback);
			}
		};
		const fetchMock = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			if (url.endsWith('/login')) return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
			return Promise.resolve(new Response(null, { status: 204 }));
		});
		const { controller } = setup(fetchMock as unknown as typeof fetch, { locks: spyLocks });

		controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		await vi.waitFor(() => expect(controller.getState().tag).toBe('connecting'));
		controller.dispatch({ type: 'LogoutRequested' });
		await vi.waitFor(() => expect(recorded).toHaveLength(2));

		expect(recorded).toEqual([
			{ name: 'semmachina:session-cookie', mode: 'exclusive', hasSignal: true },
			{ name: 'semmachina:session-cookie', mode: 'shared', hasSignal: false }
		]);

		// Pre-aborted signal passed directly to createInMemoryLockManager rejects immediately without running callback.
		const aborted = new AbortController();
		aborted.abort();
		let ran = false;
		await expect(
			backing.request(
				'semmachina:session-cookie',
				{ mode: 'exclusive', signal: aborted.signal },
				async () => {
					ran = true;
				}
			)
		).rejects.toMatchObject({ name: 'AbortError' });
		expect(ran).toBe(false);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('coordinates shared logout and exclusive login across two independent storage-lock realms without navigator.locks', async () => {
		const SECOND_SESSION_CSRF = 'y'.repeat(43);
		const backing = new Map<string, string>();
		const listenersA = new Set<() => void>();
		const listenersB = new Set<() => void>();
		const makeTarget = (listeners: Set<() => void>) => ({
			addEventListener(type: string, listener: () => void) {
				if (type === 'storage') listeners.add(listener);
			},
			removeEventListener(type: string, listener: () => void) {
				if (type === 'storage') listeners.delete(listener);
			}
		});
		const notifyOther = (other: Set<() => void>) => {
			for (const listener of [...other]) listener();
		};
		const makeStorage = (otherListeners: Set<() => void>): StorageLike => ({
			get length() {
				return backing.size;
			},
			key(index: number) {
				return [...backing.keys()][index] ?? null;
			},
			getItem(key: string) {
				return backing.get(key) ?? null;
			},
			setItem(key: string, value: string) {
				backing.set(key, value);
				notifyOther(otherListeners);
			},
			removeItem(key: string) {
				backing.delete(key);
				notifyOther(otherListeners);
			}
		});

		// Two completely separate lock manager instances with zero shared in-memory state.
		const realmALocks = createStorageLockManager(makeStorage(listenersB), makeTarget(listenersA));
		const realmBLocks = createStorageLockManager(makeStorage(listenersA), makeTarget(listenersB));

		let resolveLogoutA!: (value: Response) => void;
		const sequence: string[] = [];
		const fetchA = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				sequence.push('A:preauth');
				return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			}
			if (url.endsWith('/login')) {
				sequence.push('A:login');
				return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
			}
			sequence.push('A:logout:start');
			return new Promise<Response>((resolve) => {
				resolveLogoutA = (value) => {
					sequence.push('A:logout:settled');
					resolve(value);
				};
			});
		});
		const fetchB = vi.fn((input: RequestInfo | URL) => {
			const url = String(input);
			if (url.endsWith('/preauth')) {
				sequence.push('B:preauth');
				return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			}
			sequence.push('B:login');
			return Promise.resolve(response(200, { csrf: SECOND_SESSION_CSRF }));
		});

		const tabA = setup(fetchA as unknown as typeof fetch, { locks: realmALocks });
		const tabB = setup(fetchB as unknown as typeof fetch, { locks: realmBLocks });

		tabA.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret-a' });
		await vi.waitFor(() => expect(tabA.controller.getState().tag).toBe('connecting'));
		tabA.controller.dispatch({ type: 'LogoutRequested' });
		expect(tabA.controller.getState().tag).toBe('signed_out');

		// Storage lease holds no secrets or CSRF values.
		const snapshotDuringLogout = JSON.stringify([...backing.entries()]);
		expect(snapshotDuringLogout).not.toContain('secret-a');
		expect(snapshotDuringLogout).not.toContain(SESSION_CSRF);
		expect(snapshotDuringLogout).not.toContain(PREAUTH_CSRF);

		tabB.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret-b' });
		await Promise.resolve();
		await Promise.resolve();
		expect(sequence).toEqual(['A:preauth', 'A:login', 'A:logout:start']);

		resolveLogoutA(new Response(null, { status: 204 }));
		await vi.waitFor(() =>
			expect(tabB.controller.getState()).toMatchObject({
				tag: 'connecting',
				sessionCsrf: SECOND_SESSION_CSRF
			})
		);
		expect(sequence).toEqual([
			'A:preauth',
			'A:login',
			'A:logout:start',
			'A:logout:settled',
			'B:preauth',
			'B:login'
		]);
		expect(backing.size).toBe(0);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('delivers or revokes every minted session when destroy occurs on either side of exclusive lock callback completion', async () => {
		// Side 1: destroy() BEFORE login settles (inside callback before continuation resumes) -> MUST revoke via logout.
		let resolveLoginBeforeDestroy!: (value: Response) => void;
		const beforeDestroyLogouts: string[] = [];
		const beforeDestroyFetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/preauth')) return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			if (url.endsWith('/login')) {
				return new Promise<Response>((resolve) => {
					resolveLoginBeforeDestroy = resolve;
				});
			}
			beforeDestroyLogouts.push((init?.headers as Record<string, string>)['x-csrf-token']);
			return Promise.resolve(new Response(null, { status: 204 }));
		});
		const beforeSide = setup(beforeDestroyFetch as unknown as typeof fetch);
		const beforeStates: string[] = [];
		beforeSide.controller.subscribe((state) => beforeStates.push(state.tag));
		beforeSide.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		await vi.waitFor(() => expect(beforeDestroyFetch).toHaveBeenCalledTimes(2));
		beforeSide.controller.destroy();
		resolveLoginBeforeDestroy(response(200, { csrf: SESSION_CSRF }));
		await vi.waitFor(() => expect(beforeDestroyLogouts).toEqual([SESSION_CSRF]));
		expect(beforeStates).toEqual(['signed_out', 'authenticating']);
		expect(beforeSide.sockets).toHaveLength(0);

		// Side 2: destroy() AFTER exclusive lock callback completes while outer lock promise is still settling -> MUST already be delivered (never silently dropped).
		let signalCallbackCompleted!: () => void;
		const callbackCompleted = new Promise<void>((resolve) => {
			signalCallbackCompleted = resolve;
		});
		let releaseOuterLock!: () => void;
		const outerLockRelease = new Promise<void>((resolve) => {
			releaseOuterLock = resolve;
		});
		const controlledLocks: LockManagerLike = {
			async request(_name, _options, callback) {
				const result = await callback();
				signalCallbackCompleted();
				await outerLockRelease;
				return result;
			}
		};
		const afterDestroyLogouts: string[] = [];
		const afterDestroyFetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith('/preauth')) return Promise.resolve(response(200, { csrf: PREAUTH_CSRF }));
			if (url.endsWith('/login')) return Promise.resolve(response(200, { csrf: SESSION_CSRF }));
			afterDestroyLogouts.push((init?.headers as Record<string, string>)['x-csrf-token']);
			return Promise.resolve(new Response(null, { status: 204 }));
		});
		const afterSide = setup(afterDestroyFetch as unknown as typeof fetch, {
			locks: controlledLocks
		});
		const afterStates: string[] = [];
		afterSide.controller.subscribe((state) => afterStates.push(state.tag));
		afterSide.controller.dispatch({ type: 'AuthenticateRequested', credential: 'secret' });
		await callbackCompleted;

		// Session MUST already have been delivered inside the callback before the outer lock settles.
		expect(afterStates).toEqual(['signed_out', 'authenticating', 'connecting']);
		expect(afterSide.sockets).toHaveLength(1);

		afterSide.controller.destroy();
		expect(afterSide.sockets[0].close).toHaveBeenCalledOnce();
		releaseOuterLock();
		await Promise.resolve();
		await Promise.resolve();
		expect(afterStates).toEqual(['signed_out', 'authenticating', 'connecting']);
		expect(afterDestroyLogouts).toEqual([]);
	});
});
