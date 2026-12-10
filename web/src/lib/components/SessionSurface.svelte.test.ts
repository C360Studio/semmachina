import { createRawSnippet } from 'svelte';
import { render } from 'vitest-browser-svelte';
import { describe, expect, it, vi } from 'vitest';

import { rolledDelivery } from '../player-v1/fixtures';
import type { TurnDelivery } from '../player-v1/parser';
import type { SessionController } from '../player-session/session-controller';
import type { SessionEvent, SessionState } from '../player-session/session-machine';
import SessionSurface from './SessionSurface.svelte';

const signedOut = (authenticationGeneration = 0): SessionState => ({
	tag: 'signed_out',
	authenticationGeneration,
	connectionGeneration: 0,
	operationGeneration: 0
});

class FakeController implements SessionController {
	state: SessionState = signedOut();
	events: SessionEvent[] = [];
	destroy = vi.fn();
	unsubscribe = vi.fn();
	#subscriber?: (state: SessionState) => void;

	getState(): SessionState {
		return this.state;
	}

	subscribe(subscriber: (state: SessionState) => void): () => void {
		this.#subscriber = subscriber;
		subscriber(this.state);
		return this.unsubscribe;
	}

	dispatch(event: SessionEvent): void {
		this.events.push(event);
	}

	emit(state: SessionState): void {
		this.state = state;
		this.#subscriber?.(state);
	}
}

const connecting = (
	authenticationGeneration = 1
): Extract<SessionState, { tag: 'connecting' }> => ({
	tag: 'connecting',
	authenticationGeneration,
	connectionGeneration: authenticationGeneration,
	operationGeneration: 0,
	sessionCsrf: `csrf-${authenticationGeneration}`,
	resume: { kind: 'idle' }
});

const idle = (authenticationGeneration = 1): Extract<SessionState, { tag: 'idle' }> => ({
	tag: 'idle',
	authenticationGeneration,
	connectionGeneration: authenticationGeneration,
	operationGeneration: 0,
	sessionCsrf: `csrf-${authenticationGeneration}`
});

const terminal = (
	delivery: TurnDelivery,
	authenticationGeneration = 1
): Extract<SessionState, { tag: 'terminal' }> => ({
	...idle(authenticationGeneration),
	tag: 'terminal',
	intent: {
		text: 'Open',
		idempotencyKey: 'key-1',
		watermark: 'empty',
		ids: { actionId: delivery.result.action_id, turnId: delivery.result.turn_id }
	},
	delivery
});

const world = Object.freeze({
	places: Object.freeze([
		Object.freeze({
			id: 'place.gate',
			label: 'Gate',
			connections: Object.freeze(['place.square'])
		}),
		Object.freeze({ id: 'place.square', label: 'Square', connections: Object.freeze([]) })
	]),
	clock: Object.freeze({ state: 'configured' as const, label: 'Day', value: 3, unit: 'days' })
});

const secondWorld = Object.freeze({
	places: Object.freeze([
		Object.freeze({
			id: 'place.courtyard',
			label: 'Fresh Courtyard',
			connections: Object.freeze([])
		})
	]),
	clock: Object.freeze({ state: 'configured' as const, label: 'Day', value: 4, unit: 'days' })
});

describe('SessionSurface', () => {
	// spec: player-session-surface / Canonical /play and /creator routes share one bounded session surface
	it('renders player-first sign-in and header framing without creator controls or signed-out Sign out button', async () => {
		const controller = new FakeController();
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader: async () => world,
			keyFactory: () => 'key-1'
		});

		await expect.element(screen.getByRole('form', { name: 'World sign-in' })).toBeVisible();
		expect(screen.getByText(/Creator surface/i).query()).toBeNull();
		expect(screen.getByRole('button', { name: 'Sign out' }).query()).toBeNull();
		expect(screen.getByRole('group', { name: 'Presentation' }).query()).toBeNull();

		controller.emit({
			tag: 'authenticating',
			authenticationGeneration: 1,
			connectionGeneration: 0,
			operationGeneration: 0
		});
		expect(screen.getByRole('button', { name: 'Sign out' }).query()).toBeNull();

		controller.emit(idle());
		await expect.element(screen.getByRole('button', { name: 'Sign out' })).toBeEnabled();
		expect(screen.getByText(/Creator surface/i).query()).toBeNull();
		expect(screen.getByRole('group', { name: 'Presentation' }).query()).toBeNull();
	});

	// spec: world-graph-projection / Projection bootstrap fails closed with an explicit retry
	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('offers an accessible explicit retry, keeps Sign out enabled during world failure, and restores controls only after projection succeeds', async () => {
		const controller = new FakeController();
		let resolveRetry: ((value: typeof world) => void) | undefined;
		const worldLoader = vi
			.fn<() => Promise<typeof world>>()
			.mockRejectedValueOnce(new Error('index_not_ready'))
			.mockImplementationOnce(() => new Promise((resolve) => (resolveRetry = resolve)));
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1'
		});

		controller.emit(idle());
		await expect
			.element(screen.getByRole('alert'))
			.toHaveTextContent('World projection unavailable. Session controls are disabled.');
		const signOutButton = screen.getByRole('button', { name: 'Sign out' });
		await expect.element(signOutButton).toBeEnabled();
		await signOutButton.click();
		expect(controller.events.at(-1)).toEqual({ type: 'LogoutRequested' });

		const retry = screen.getByRole('button', { name: 'Retry world projection' });
		await retry.click();
		await expect.element(screen.getByRole('status')).toHaveTextContent('Loading world.');
		expect(screen.getByRole('alert').query()).toBeNull();
		expect(screen.getByRole('button', { name: 'Retry world projection' }).query()).toBeNull();
		expect(screen.getByRole('textbox', { name: 'What do you do?' }).query()).toBeNull();

		resolveRetry?.(world);
		await expect.element(screen.getByRole('region', { name: 'World topology' })).toBeVisible();
		await expect.element(screen.getByRole('textbox', { name: 'What do you do?' })).toBeEnabled();
		expect(worldLoader).toHaveBeenCalledTimes(2);
	});

	// spec: player-session-surface / A bounded same-origin bridge protects the upstream player credential
	it('clears credentials on submit, loads the world once after authentication, and tears down', async () => {
		const controller = new FakeController();
		const worldLoader = vi.fn(async () => world);
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1'
		});
		const credential = screen.getByLabelText('World passphrase');

		await credential.fill('creator-secret');
		await screen.getByRole('button', { name: 'Enter world' }).click();
		expect(controller.events).toEqual([
			{ type: 'AuthenticateRequested', credential: 'creator-secret' }
		]);
		await expect.element(credential).toHaveValue('');

		controller.emit(connecting());
		await vi.waitFor(() => expect(worldLoader).toHaveBeenCalledOnce());
		controller.emit(idle());
		await expect.element(screen.getByRole('region', { name: 'World topology' })).toBeVisible();
		await expect
			.element(screen.getByRole('status', { name: 'Clock status' }))
			.toHaveTextContent('3 days');
		expect(worldLoader).toHaveBeenCalledOnce();

		await screen.unmount();
		expect(controller.unsubscribe).toHaveBeenCalledOnce();
		expect(controller.destroy).toHaveBeenCalledOnce();
	});

	// spec: player-session-surface / Session progress and failures are explicit states
	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('delegates action, reconnect, replay, exact check, acknowledgement, and sign-out events', async () => {
		const controller = new FakeController();
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader: async () => world,
			keyFactory: () => 'key-1'
		});
		controller.emit(idle());
		const action = screen.getByRole('textbox', { name: 'What do you do?' });
		await action.fill('Open the gate');
		await screen.getByRole('button', { name: 'Submit' }).click();
		expect(controller.events.at(-1)).toEqual({
			type: 'IntentCreated',
			text: 'Open the gate',
			idempotencyKey: 'key-1'
		});

		controller.emit({ ...connecting(), tag: 'reconnecting', resume: { kind: 'idle' } });
		await screen.getByRole('button', { name: 'Reconnect' }).click();
		expect(controller.events.at(-1)).toEqual({ type: 'ReconnectRequested' });

		controller.emit({
			...idle(),
			tag: 'recovery_required',
			intent: { text: 'Open', idempotencyKey: 'key-1', watermark: 'empty' },
			replayExplanation: 'Exact reducer explanation.'
		});
		await expect.element(screen.getByText('Exact reducer explanation.')).toBeVisible();
		await screen.getByRole('button', { name: 'Authorize exact replay' }).click();
		expect(controller.events.at(-1)).toEqual({ type: 'ReplayAuthorized' });

		controller.emit({
			...idle(),
			tag: 'recovering_exact',
			intent: {
				text: 'Open',
				idempotencyKey: 'key-1',
				watermark: 'empty',
				ids: { actionId: 'act-1', turnId: 'turn-act-1' }
			},
			operation: null,
			refusal: { code: 'not_ready', message: 'Still resolving.' }
		});
		await screen.getByRole('button', { name: 'Check exact result' }).click();
		expect(controller.events.at(-1)).toEqual({ type: 'CheckExactRequested' });

		controller.emit({
			...idle(),
			tag: 'refused',
			intent: { text: 'Open', idempotencyKey: 'key-1' },
			refusal: { code: 'invalid_field', message: 'Be specific.', field: 'text' }
		});
		await expect.element(action).toBeEnabled();
		await expect.element(action).toHaveFocus();
		await expect.element(screen.getByRole('button', { name: 'Submit' })).toBeDisabled();
		await screen.getByRole('button', { name: 'Acknowledge refusal' }).click();
		expect(controller.events.at(-1)).toEqual({ type: 'RefusalAcknowledged' });

		await screen.getByRole('button', { name: 'Sign out' }).click();
		expect(controller.events.at(-1)).toEqual({ type: 'LogoutRequested' });
	});

	// spec: player-session-surface / The creator surface uses the existing authenticated player protocol
	it('does not create an intent or clear invalid action text before a valid dispatch', async () => {
		const controller = new FakeController();
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader: async () => world,
			keyFactory: () => 'key-1'
		});
		controller.emit(idle());
		const action = screen.getByRole('textbox', { name: 'What do you do?' });
		const submit = screen.getByRole('button', { name: 'Submit' });
		const oversized = '€'.repeat(1366);

		await action.fill(oversized);
		await expect.element(submit).toBeDisabled();
		await expect.element(action).toHaveValue(oversized);
		await expect.element(action).toHaveFocus();
		expect(controller.events.some((event) => event.type === 'IntentCreated')).toBe(false);

		await action.fill('Open the gate');
		await submit.click();
		expect(controller.events.at(-1)).toEqual({
			type: 'IntentCreated',
			text: 'Open the gate',
			idempotencyKey: 'key-1'
		});
		await expect.element(action).toHaveValue('');
	});

	// spec: turn-resolution-projection / Terminal results are deduplicated by canonical identity
	it('renders and focuses only the current machine terminal once per canonical identity', async () => {
		const controller = new FakeController();
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader: async () => world,
			keyFactory: () => 'key-1'
		});
		const terminalState = terminal(rolledDelivery as unknown as TurnDelivery);

		controller.emit(terminalState);
		const terminalRegion = screen.getByRole('region', {
			name: `Terminal resolution for turn ${rolledDelivery.result.turn_id}`
		});
		const resolution = screen.getByRole('article', {
			name: `Resolution for turn ${rolledDelivery.result.turn_id}`
		});
		await expect.element(terminalRegion).toHaveFocus();
		await expect.element(resolution).toBeVisible();
		expect(resolution.length).toBe(1);
		// The mechanics disclosure defaults closed in fiction presentation
		// (SessionSurface's default); expand it before asserting on dl content.
		await resolution.getByText('Mechanics').click();
		await expect.element(screen.getByText('hint (hint level: connect)')).toBeVisible();

		const continueButton = screen.getByRole('button', { name: 'Continue' });
		continueButton.element().focus();
		controller.emit(terminalState);
		await expect.element(continueButton).toHaveFocus();
		expect(resolution.length).toBe(1);

		await continueButton.click();
		expect(controller.events.at(-1)).toEqual({ type: 'TerminalAcknowledged' });
	});

	// spec: turn-resolution-projection / Terminal results are deduplicated by canonical identity
	it('accumulates one past history entry above the current resolution when a second distinct terminal arrives', async () => {
		const controller = new FakeController();
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader: async () => world,
			keyFactory: () => 'key-1'
		});
		const firstDelivery = rolledDelivery as unknown as TurnDelivery;
		const secondDelivery = {
			...rolledDelivery,
			result: {
				...rolledDelivery.result,
				turn_id: 'turn-act-2',
				action_id: 'act-2',
				narration_ref: 'obj://ARTIFACTS/narration/turn-act-2',
				resolution: { ...rolledDelivery.result.resolution, band: 'full' }
			},
			narration: {
				...rolledDelivery.narration,
				turn_id: 'turn-act-2',
				band: 'full',
				prose: 'The second latch gives way cleanly.'
			}
		} as unknown as TurnDelivery;

		controller.emit(terminal(firstDelivery));
		await expect
			.element(
				screen.getByRole('article', {
					name: `Resolution for turn ${rolledDelivery.result.turn_id}`
				})
			)
			.toBeVisible();
		expect(screen.container.querySelectorAll('.history-entry')).toHaveLength(0);

		controller.emit(terminal(secondDelivery));
		await expect
			.element(screen.getByRole('article', { name: 'Resolution for turn turn-act-2' }))
			.toBeVisible();

		const historyEntries = screen.container.querySelectorAll('.history-entry');
		expect(historyEntries).toHaveLength(1);
		expect(historyEntries[0].textContent).toContain('You: Open');
		expect(historyEntries[0].textContent).toContain('The hinges scream, but the gate gives.');
		const chip = historyEntries[0].querySelector('[data-band]');
		expect(chip?.getAttribute('data-band')).toBe('partial');
		expect(chip?.textContent).toBe('partial');
		expect(
			screen
				.getByRole('article', {
					name: `Resolution for turn ${rolledDelivery.result.turn_id}`
				})
				.query()
		).toBeNull();
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('clears draft text, turn history, and world state on sign-out and reloads cleanly on re-sign-in', async () => {
		const controller = new FakeController();
		const worldLoader = vi
			.fn<() => Promise<typeof world | typeof secondWorld>>()
			.mockResolvedValueOnce(world)
			.mockResolvedValueOnce(secondWorld);
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1'
		});
		const firstDelivery = rolledDelivery as unknown as TurnDelivery;
		const secondDelivery = {
			...rolledDelivery,
			result: { ...rolledDelivery.result, turn_id: 'turn-act-2', action_id: 'act-2' }
		} as unknown as TurnDelivery;

		controller.emit(idle(1));
		await expect.element(screen.getByRole('textbox', { name: 'What do you do?' })).toBeEnabled();
		await screen.getByRole('textbox', { name: 'What do you do?' }).fill('Unsent draft action');
		controller.emit(terminal(firstDelivery, 1));
		await expect
			.element(
				screen.getByRole('article', {
					name: `Resolution for turn ${rolledDelivery.result.turn_id}`
				})
			)
			.toBeVisible();
		controller.emit(terminal(secondDelivery, 1));
		await expect
			.element(screen.getByRole('article', { name: 'Resolution for turn turn-act-2' }))
			.toBeVisible();
		expect(screen.container.querySelectorAll('.history-entry')).toHaveLength(1);

		await screen.getByRole('button', { name: 'Sign out' }).click();
		expect(controller.events.at(-1)).toEqual({ type: 'LogoutRequested' });
		// Real session-machine preserves authenticationGeneration on LogoutRequested.
		controller.emit(signedOut(1));
		await expect.element(screen.getByRole('form', { name: 'World sign-in' })).toBeVisible();
		expect(screen.container.querySelectorAll('.history-entry')).toHaveLength(0);
		expect(screen.getByRole('region', { name: 'World topology' }).query()).toBeNull();

		controller.emit(idle(2));
		await expect.element(screen.getByText('Fresh Courtyard', { exact: true })).toBeVisible();
		await expect.element(screen.getByRole('textbox', { name: 'What do you do?' })).toHaveValue('');
		expect(screen.container.querySelectorAll('.history-entry')).toHaveLength(0);
		expect(screen.getByRole('article', { name: /Resolution for turn/ }).query()).toBeNull();
		expect(worldLoader).toHaveBeenCalledTimes(2);
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('ignores a stale prior-generation world load settling after re-sign-in while the new load is pending', async () => {
		const controller = new FakeController();
		let resolveFirstLoad: ((value: typeof world) => void) | undefined;
		let resolveSecondLoad: ((value: typeof secondWorld) => void) | undefined;
		const worldLoader = vi
			.fn<() => Promise<typeof world | typeof secondWorld>>()
			.mockImplementationOnce(() => new Promise((resolve) => (resolveFirstLoad = resolve)))
			.mockImplementationOnce(() => new Promise((resolve) => (resolveSecondLoad = resolve)));
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1'
		});

		controller.emit(idle(1));
		await expect.element(screen.getByText('Loading world.')).toBeVisible();
		expect(worldLoader).toHaveBeenCalledTimes(1);

		// Sign out while load 1 is still pending (authenticationGeneration stays 1).
		controller.emit(signedOut(1));
		await expect.element(screen.getByRole('form', { name: 'World sign-in' })).toBeVisible();

		// Sign in again as generation 2; load 2 starts and remains pending.
		controller.emit(idle(2));
		await expect.element(screen.getByText('Loading world.')).toBeVisible();
		expect(worldLoader).toHaveBeenCalledTimes(2);

		// Stale load 1 resolves while load 2 is still pending: must NOT populate
		// stale world or clear loading status for generation 2.
		resolveFirstLoad?.(world);
		await Promise.resolve();
		await Promise.resolve();
		await expect.element(screen.getByText('Loading world.')).toBeVisible();
		expect(screen.getByRole('region', { name: 'World topology' }).query()).toBeNull();
		expect(screen.getByRole('alert').query()).toBeNull();

		// Load 2 resolves cleanly with generation 2's world.
		resolveSecondLoad?.(secondWorld);
		await expect.element(screen.getByText('Fresh Courtyard', { exact: true })).toBeVisible();
		expect(screen.getByText('Loading world.').query()).toBeNull();
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('ignores a stale prior-generation world load rejecting after re-sign-in while the new load is pending', async () => {
		const controller = new FakeController();
		let rejectFirstLoad: ((reason: Error) => void) | undefined;
		let resolveSecondLoad: ((value: typeof secondWorld) => void) | undefined;
		const worldLoader = vi
			.fn<() => Promise<typeof world | typeof secondWorld>>()
			.mockImplementationOnce(() => new Promise((_resolve, reject) => (rejectFirstLoad = reject)))
			.mockImplementationOnce(() => new Promise((resolve) => (resolveSecondLoad = resolve)));
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1'
		});

		controller.emit(idle(1));
		await expect.element(screen.getByText('Loading world.')).toBeVisible();

		controller.emit(signedOut(1));
		controller.emit(idle(2));
		await expect.element(screen.getByText('Loading world.')).toBeVisible();

		rejectFirstLoad?.(new Error('session_revoked'));
		await Promise.resolve();
		await Promise.resolve();
		await expect.element(screen.getByText('Loading world.')).toBeVisible();
		expect(screen.getByRole('alert').query()).toBeNull();

		resolveSecondLoad?.(secondWorld);
		await expect.element(screen.getByText('Fresh Courtyard', { exact: true })).toBeVisible();
		expect(screen.getByText('Loading world.').query()).toBeNull();
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('ignores a stale prior-generation world load settling while signed out in the same generation', async () => {
		const controller = new FakeController();
		let resolveFirstLoad: ((value: typeof world) => void) | undefined;
		let resolveSecondLoad: ((value: typeof secondWorld) => void) | undefined;
		const worldLoader = vi
			.fn<() => Promise<typeof world | typeof secondWorld>>()
			.mockImplementationOnce(() => new Promise((resolve) => (resolveFirstLoad = resolve)))
			.mockImplementationOnce(() => new Promise((resolve) => (resolveSecondLoad = resolve)));
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1'
		});

		controller.emit(idle(1));
		await expect.element(screen.getByText('Loading world.')).toBeVisible();
		// Logout preserves authenticationGeneration=1 while clearing sessionCsrf.
		controller.emit(signedOut(1));
		await expect.element(screen.getByRole('form', { name: 'World sign-in' })).toBeVisible();

		// Stale load resolves while signed out in generation 1; must be ignored
		// because hasAuthenticatedSession(sessionState) is false.
		resolveFirstLoad?.(world);
		await Promise.resolve();
		await Promise.resolve();

		// Re-entering with generation 1 while load 2 is pending must not display
		// the stale world written during signed_out.
		controller.emit(idle(1));
		await expect.element(screen.getByText('Loading world.')).toBeVisible();
		expect(screen.getByRole('region', { name: 'World topology' }).query()).toBeNull();

		resolveSecondLoad?.(secondWorld);
		await expect.element(screen.getByText('Fresh Courtyard', { exact: true })).toBeVisible();
	});

	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('resets turn history when authenticationGeneration advances directly without an intermediate signed_out state', async () => {
		const controller = new FakeController();
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader: async () => world,
			keyFactory: () => 'key-1'
		});
		const firstDelivery = rolledDelivery as unknown as TurnDelivery;
		const secondDelivery = {
			...rolledDelivery,
			result: { ...rolledDelivery.result, turn_id: 'turn-act-2', action_id: 'act-2' }
		} as unknown as TurnDelivery;

		controller.emit(terminal(firstDelivery, 1));
		await expect
			.element(
				screen.getByRole('article', {
					name: `Resolution for turn ${rolledDelivery.result.turn_id}`
				})
			)
			.toBeVisible();
		controller.emit(terminal(secondDelivery, 1));
		await expect
			.element(screen.getByRole('article', { name: 'Resolution for turn turn-act-2' }))
			.toBeVisible();
		expect(screen.container.querySelectorAll('.history-entry')).toHaveLength(1);

		controller.emit(idle(2));

		await vi.waitFor(() =>
			expect(screen.container.querySelectorAll('.history-entry')).toHaveLength(0)
		);
		expect(screen.getByRole('article', { name: /Resolution for turn/ }).query()).toBeNull();
	});

	// spec: player-session-surface / Session progress and failures are explicit states
	// spec: player-session-surface / Authenticated sessions provide an explicit accessible Sign out control
	it('removes terminal presentation and fails closed on protocol_error while keeping Sign out enabled', async () => {
		const controller = new FakeController();
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader: async () => world,
			keyFactory: () => 'key-1'
		});
		controller.emit(terminal(rolledDelivery as unknown as TurnDelivery));
		await expect
			.element(
				screen.getByRole('article', {
					name: `Resolution for turn ${rolledDelivery.result.turn_id}`
				})
			)
			.toBeVisible();
		controller.emit({
			...idle(),
			tag: 'protocol_error',
			protocolFailure: {
				kind: 'correlation',
				message: 'conflicting terminal content for one identity'
			}
		});

		await expect
			.element(screen.getByRole('alert'))
			.toHaveTextContent('Player protocol error. Session controls are disabled.');
		await expect.element(screen.getByRole('textbox', { name: 'What do you do?' })).toBeDisabled();
		await expect.element(screen.getByRole('button', { name: 'Submit' })).toBeDisabled();
		expect(screen.getByRole('button', { name: 'Continue' }).query()).toBeNull();
		expect(screen.getByRole('article', { name: /Resolution for turn/ }).query()).toBeNull();
		expect(screen.getByText('Conflicting resolution evidence.').query()).toBeNull();

		const signOutButton = screen.getByRole('button', { name: 'Sign out' });
		await expect.element(signOutButton).toBeEnabled();
		await signOutButton.click();
		expect(controller.events.at(-1)).toEqual({ type: 'LogoutRequested' });
	});

	// spec: player-session-surface / Canonical /play and /creator routes share one bounded session surface
	it('renders headerControls in the authenticated header and toggles ResolutionCard presentation without controller traffic', async () => {
		const controller = new FakeController();
		const worldLoader = vi.fn(async () => world);
		const headerControls = createRawSnippet(() => ({
			render: () => '<span data-testid="creator-slot">Creator</span>'
		}));
		const screen = await render(SessionSurface, {
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1',
			presentation: 'fiction',
			headerControls
		});

		expect(screen.getByTestId('creator-slot').query()).toBeNull();
		controller.emit(terminal(rolledDelivery as unknown as TurnDelivery));
		await expect.element(screen.getByTestId('creator-slot')).toBeVisible();
		await expect.element(screen.getByRole('button', { name: 'Sign out' })).toBeEnabled();

		const details = screen.container.querySelector('details.mechanics') as HTMLDetailsElement;
		expect(details).not.toBeNull();
		expect(details.open).toBe(false);
		expect(details.getAttribute('data-presentation')).toBe('fiction');

		await screen.rerender({
			controllerFactory: () => controller,
			worldLoader,
			keyFactory: () => 'key-1',
			presentation: 'crunch',
			headerControls
		});
		expect(details.open).toBe(true);
		expect(details.getAttribute('data-presentation')).toBe('crunch');
		expect(controller.events).toEqual([]);
		expect(worldLoader).toHaveBeenCalledOnce();
	});
});
