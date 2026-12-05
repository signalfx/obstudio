import * as assert from 'node:assert/strict';
import test from 'node:test';
import { AttachedObserverStopNotifier } from '../observer-stop-prompt';

function createHarness(overrides: {
	attached?: () => boolean;
	unreachable?: () => Promise<boolean>;
	answer?: () => boolean;
} = {}) {
	const counts = { logs: 0, probes: 0, prompts: 0, restarts: 0 };
	const notifier = new AttachedObserverStopNotifier({
		isAttachedToExternalRuntime: overrides.attached ?? (() => true),
		isRuntimeUnreachable: async () => {
			counts.probes += 1;
			return overrides.unreachable ? overrides.unreachable() : true;
		},
		askToRestart: async () => {
			counts.prompts += 1;
			return overrides.answer ? overrides.answer() : true;
		},
		restart: async () => {
			counts.restarts += 1;
		},
		log: () => {
			counts.logs += 1;
		},
	});
	return { counts, notifier };
}

test('an unreachable attached runtime prompts once and restarts when the user agrees', async () => {
	const { counts, notifier } = createHarness();
	await Promise.all([notifier.notifyPossibleStop(), notifier.notifyPossibleStop(), notifier.notifyPossibleStop()]);
	await notifier.notifyPossibleStop();
	assert.deepEqual({ prompts: counts.prompts, restarts: counts.restarts }, { prompts: 1, restarts: 1 });
});

test('a reachable runtime never prompts', async () => {
	const { counts, notifier } = createHarness({ unreachable: async () => false });
	await notifier.notifyPossibleStop();
	assert.deepEqual({ prompts: counts.prompts, restarts: counts.restarts }, { prompts: 0, restarts: 0 });
});

test('a runtime the extension owns is not probed or prompted about', async () => {
	const { counts, notifier } = createHarness({ attached: () => false });
	await notifier.notifyPossibleStop();
	assert.deepEqual(counts, { logs: 0, probes: 0, prompts: 0, restarts: 0 });
});

test('Not Now does not restart and does not nag until the extension attaches again', async () => {
	const { counts, notifier } = createHarness({ answer: () => false });
	await notifier.notifyPossibleStop();
	await notifier.notifyPossibleStop();
	assert.deepEqual({ prompts: counts.prompts, restarts: counts.restarts }, { prompts: 1, restarts: 0 });

	notifier.reset();
	await notifier.notifyPossibleStop();
	assert.equal(counts.prompts, 2);
});

test('no prompt when the extension detaches while the health check runs', async () => {
	let attached = true;
	const { counts, notifier } = createHarness({
		attached: () => attached,
		unreachable: async () => {
			attached = false;
			return true;
		},
	});
	await notifier.notifyPossibleStop();
	assert.deepEqual({ prompts: counts.prompts, restarts: counts.restarts }, { prompts: 0, restarts: 0 });
});

test('a failing health check is logged, does not throw and does not block a later check', async () => {
	let fail = true;
	const { counts, notifier } = createHarness({
		unreachable: async () => {
			if (fail) {
				throw new Error('probe exploded');
			}
			return true;
		},
	});
	await notifier.notifyPossibleStop();
	assert.deepEqual({ logs: counts.logs, prompts: counts.prompts }, { logs: 1, prompts: 0 });

	fail = false;
	await notifier.notifyPossibleStop();
	assert.equal(counts.prompts, 1);
});
