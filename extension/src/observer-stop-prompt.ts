/**
 * A runtime that a plugin started can stop itself when idle. When the extension
 * has attached to such a runtime it has no process to watch, so an open panel
 * would keep pointing at a dead port. This notifier turns a failed request or a
 * dropped telemetry socket into a single "restart?" prompt, confirmed by one
 * health check. It never starts anything itself: only the user's answer does.
 */
export type AttachedObserverStopDeps = {
	/** True while the extension is attached to a runtime it did not start. */
	isAttachedToExternalRuntime(): boolean;
	/** One health check. True only when the runtime cannot be reached at all. */
	isRuntimeUnreachable(): Promise<boolean>;
	/** Shows the prompt. Resolves true when the user chose to restart. */
	askToRestart(): PromiseLike<boolean>;
	restart(): PromiseLike<unknown>;
	log(message: string): void;
};

export class AttachedObserverStopNotifier {
	private checking = false;
	private prompted = false;

	constructor(private readonly deps: AttachedObserverStopDeps) {}

	/** Call when a request failed or the telemetry socket closed. */
	async notifyPossibleStop(): Promise<void> {
		if (this.checking || this.prompted || !this.deps.isAttachedToExternalRuntime()) {
			return;
		}
		this.checking = true;
		try {
			if (!(await this.deps.isRuntimeUnreachable())) {
				return;
			}
			// The user may have restarted, or the extension detached, during the probe.
			if (!this.deps.isAttachedToExternalRuntime()) {
				return;
			}
			this.prompted = true;
			this.deps.log('Attached Splunk Observability Studio is no longer reachable; offering a restart.');
			if (await this.deps.askToRestart()) {
				await this.deps.restart();
			}
		} catch (error) {
			this.deps.log(`Could not check whether the attached Splunk Observability Studio stopped: ${String(error)}`);
		} finally {
			this.checking = false;
		}
	}

	/** Call whenever the extension attaches to or starts a runtime, so a later stop can prompt again. */
	reset(): void {
		this.prompted = false;
	}
}
