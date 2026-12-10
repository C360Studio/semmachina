import { createPlayerSocket, type PlayerSocketDependencies } from './player-socket';
import {
	createSessionState,
	reduceSession,
	type SessionEffect,
	type SessionEvent,
	type SessionState
} from './session-machine';

export interface SessionController {
	getState(): SessionState;
	subscribe(subscriber: (state: SessionState) => void): () => void;
	dispatch(event: SessionEvent): void;
	destroy(): void;
}

export type SessionCookieLockMode = 'shared' | 'exclusive';

export interface LockManagerLike {
	request<T>(
		name: string,
		options: { readonly mode: SessionCookieLockMode; readonly signal?: AbortSignal },
		callback: () => Promise<T>
	): Promise<T>;
}

export interface SessionControllerDependencies {
	readonly fetch: typeof fetch;
	readonly origin: string;
	readonly createWebSocket: PlayerSocketDependencies['createWebSocket'];
	readonly locks?: LockManagerLike;
}

const SESSION_COOKIE_LOCK_NAME = 'semmachina:session-cookie';

function abortError(): Error {
	const error = new Error('aborted');
	error.name = 'AbortError';
	return error;
}

interface PendingLockRequest {
	readonly mode: SessionCookieLockMode;
	readonly grant: () => void;
	readonly cleanup: () => void;
}

export function createInMemoryLockManager(): LockManagerLike {
	const queues = new Map<
		string,
		{ activeMode: SessionCookieLockMode | null; activeCount: number; queue: PendingLockRequest[] }
	>();

	const stateFor = (name: string) => {
		let state = queues.get(name);
		if (state === undefined) {
			state = { activeMode: null, activeCount: 0, queue: [] };
			queues.set(name, state);
		}
		return state;
	};

	const drain = (name: string): void => {
		const state = queues.get(name);
		if (state === undefined) return;
		while (state.queue.length > 0) {
			const head = state.queue[0];
			if (state.activeMode === null) {
				state.activeMode = head.mode;
				state.activeCount = 1;
				state.queue.shift();
				head.cleanup();
				head.grant();
				if (state.activeMode === 'exclusive') return;
			} else if (state.activeMode === 'shared' && head.mode === 'shared') {
				state.activeCount += 1;
				state.queue.shift();
				head.cleanup();
				head.grant();
			} else {
				return;
			}
		}
		if (state.activeCount === 0 && state.queue.length === 0) {
			queues.delete(name);
		}
	};

	return {
		async request<T>(
			name: string,
			options: { readonly mode: SessionCookieLockMode; readonly signal?: AbortSignal },
			callback: () => Promise<T>
		): Promise<T> {
			if (options.signal?.aborted) throw abortError();
			const state = stateFor(name);
			const canGrantImmediately =
				state.queue.length === 0 &&
				(state.activeMode === null || (state.activeMode === 'shared' && options.mode === 'shared'));
			if (canGrantImmediately) {
				state.activeMode = options.mode;
				state.activeCount += 1;
			} else {
				await new Promise<void>((resolve, reject) => {
					const onAbort = () => {
						const index = state.queue.indexOf(entry);
						if (index !== -1) state.queue.splice(index, 1);
						cleanup();
						drain(name);
						reject(abortError());
					};
					const cleanup = () => {
						options.signal?.removeEventListener('abort', onAbort);
					};
					const entry: PendingLockRequest = { mode: options.mode, grant: resolve, cleanup };
					state.queue.push(entry);
					options.signal?.addEventListener('abort', onAbort, { once: true });
				});
			}
			try {
				return await callback();
			} finally {
				state.activeCount -= 1;
				if (state.activeCount === 0) {
					state.activeMode = null;
					drain(name);
				}
			}
		}
	};
}

const fallbackLocksByOrigin = new Map<string, LockManagerLike>();

function resolveCookieLocks(origin: string, injected?: LockManagerLike): LockManagerLike {
	if (injected !== undefined) return injected;
	const nativeLocks = globalThis.navigator?.locks;
	if (nativeLocks !== undefined && typeof nativeLocks.request === 'function') {
		return nativeLocks as unknown as LockManagerLike;
	}
	let fallback = fallbackLocksByOrigin.get(origin);
	if (fallback === undefined) {
		fallback = createInMemoryLockManager();
		fallbackLocksByOrigin.set(origin, fallback);
	}
	return fallback;
}

const authenticationRefused = (authenticationGeneration: number): SessionEvent => ({
	type: 'AuthenticationRefused',
	authenticationGeneration,
	refusal: { code: 'authentication_refused', message: 'Authentication refused' }
});

function isAbort(error: unknown): boolean {
	return error instanceof DOMException
		? error.name === 'AbortError'
		: typeof error === 'object' && error !== null && 'name' in error && error.name === 'AbortError';
}

async function exactCsrf(response: Response): Promise<string> {
	if (response.status !== 200) throw new Error('authentication refused');
	const body: unknown = await response.json();
	if (typeof body !== 'object' || body === null || Array.isArray(body)) {
		throw new Error('authentication refused');
	}
	const keys = Object.keys(body);
	const csrf = (body as Record<string, unknown>).csrf;
	if (
		keys.length !== 1 ||
		keys[0] !== 'csrf' ||
		typeof csrf !== 'string' ||
		!/^[A-Za-z0-9_-]{43}$/.test(csrf)
	) {
		throw new Error('authentication refused');
	}
	return csrf;
}

export function createSessionController(
	dependencies: SessionControllerDependencies
): SessionController {
	let state = createSessionState();
	let destroyed = false;
	let draining = false;
	const queuedEvents: SessionEvent[] = [];
	const subscribers = new Set<(state: SessionState) => void>();
	const authentications = new Map<number, AbortController>();
	const base = new URL(dependencies.origin);
	const endpoint = (path: string) => new URL(path, base.origin).toString();
	const cookieLocks = resolveCookieLocks(base.origin, dependencies.locks);

	const withCookieLock = <T>(
		mode: SessionCookieLockMode,
		callback: () => Promise<T>,
		signal?: AbortSignal
	): Promise<T> => {
		if (signal?.aborted) return Promise.reject(abortError());
		const options = signal === undefined ? { mode } : { mode, signal };
		try {
			return cookieLocks.request(SESSION_COOKIE_LOCK_NAME, options, callback);
		} catch (error) {
			return Promise.reject(error);
		}
	};

	const dispatch = (event: SessionEvent): void => {
		if (destroyed) return;
		queuedEvents.push(event);
		if (draining) return;
		draining = true;
		try {
			while (!destroyed && queuedEvents.length > 0) {
				const current = queuedEvents.shift() as SessionEvent;
				const transition = reduceSession(state, current);
				state = transition.state;
				for (const subscriber of [...subscribers]) {
					if (destroyed) break;
					try {
						subscriber(state);
					} catch {
						subscribers.delete(subscriber);
					}
				}
				if (destroyed) break;
				for (const effect of transition.effects) execute(effect);
			}
		} finally {
			draining = false;
		}
	};

	const playerSocket = createPlayerSocket({
		origin: dependencies.origin,
		createWebSocket: dependencies.createWebSocket,
		emit: dispatch
	});

	const sendLogout = async (sessionCsrf: string): Promise<void> => {
		try {
			await dependencies.fetch(endpoint('/api/auth/logout'), {
				method: 'POST',
				credentials: 'same-origin',
				cache: 'no-store',
				redirect: 'error',
				headers: { 'x-csrf-token': sessionCsrf }
			});
		} catch {
			// Logout is best-effort and intentionally has no result event.
		}
	};

	const logout = async (sessionCsrf: string): Promise<void> => {
		try {
			await withCookieLock('shared', () => sendLogout(sessionCsrf));
		} catch {
			// Logout is best-effort and intentionally has no result event.
		}
	};

	const authenticate = async (
		authenticationGeneration: number,
		credential: string,
		controller: AbortController
	) => {
		const common: RequestInit = {
			method: 'POST',
			credentials: 'same-origin',
			cache: 'no-store',
			redirect: 'error',
			signal: controller.signal
		};
		try {
			const sessionCsrf = await withCookieLock(
				'exclusive',
				async () => {
					if (destroyed || controller.signal.aborted) throw abortError();
					const preauth = await exactCsrf(
						await dependencies.fetch(endpoint('/api/auth/preauth'), common)
					);
					const csrf = await exactCsrf(
						await dependencies.fetch(endpoint('/api/auth/login'), {
							...common,
							headers: { 'content-type': 'application/json' },
							body: JSON.stringify({ credential, csrf: preauth })
						})
					);
					if (destroyed) {
						await sendLogout(csrf);
						return undefined;
					}
					return csrf;
				},
				controller.signal
			);
			if (sessionCsrf === undefined || destroyed) return;
			dispatch({ type: 'Authenticated', authenticationGeneration, sessionCsrf });
		} catch (error) {
			if (!isAbort(error)) dispatch(authenticationRefused(authenticationGeneration));
		} finally {
			if (authentications.get(authenticationGeneration) === controller) {
				authentications.delete(authenticationGeneration);
			}
		}
	};

	function execute(effect: SessionEffect): void {
		try {
			switch (effect.type) {
				case 'Authenticate': {
					const controller = new AbortController();
					authentications.set(effect.authenticationGeneration, controller);
					void authenticate(effect.authenticationGeneration, effect.credential, controller);
					return;
				}
				case 'CancelAuthentication':
					authentications.get(effect.authenticationGeneration)?.abort();
					return;
				case 'OpenSocket':
					playerSocket.open(effect.connectionGeneration, effect.sessionCsrf);
					return;
				case 'CloseSocket':
					playerSocket.close(effect.connectionGeneration);
					return;
				case 'Logout':
					void logout(effect.sessionCsrf);
					return;
				case 'SendSubmit':
				case 'SendRetrieveLatest':
				case 'SendRetrieveExact':
					playerSocket.send(effect);
					return;
			}
		} catch {
			// Adapters convert operational failures into events where the protocol has one.
		}
	}

	return {
		getState: () => state,
		subscribe(subscriber) {
			if (destroyed) return () => undefined;
			subscribers.add(subscriber);
			let subscribed = true;
			try {
				subscriber(state);
			} catch {
				subscribers.delete(subscriber);
				subscribed = false;
			}
			return () => {
				if (!subscribed) return;
				subscribed = false;
				subscribers.delete(subscriber);
			};
		},
		dispatch,
		destroy() {
			if (destroyed) return;
			destroyed = true;
			queuedEvents.length = 0;
			for (const controller of authentications.values()) controller.abort();
			authentications.clear();
			playerSocket.destroy();
			subscribers.clear();
		}
	};
}
