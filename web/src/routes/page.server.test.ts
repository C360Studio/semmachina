import { isRedirect } from '@sveltejs/kit';
import { describe, expect, it } from 'vitest';

import { load } from './+page.server';

describe('root route redirect', () => {
	// spec: player-session-surface / Canonical /play and /creator routes share one bounded session surface
	it('issues a temporary 307 redirect to literal /play regardless of query parameters', () => {
		let thrown: unknown;
		try {
			load({
				url: new URL('https://play.example.test/?world=other&next=https://evil.example')
			} as Parameters<typeof load>[0]);
		} catch (error) {
			thrown = error;
		}
		expect(isRedirect(thrown)).toBe(true);
		expect(thrown).toMatchObject({ status: 307, location: '/play' });
	});
});
