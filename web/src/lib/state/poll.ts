/** Runs `fn` every `ms` while the tab is visible. Returns a stop function. */
export function poll(fn: () => unknown, ms: number): () => void {
	let timer: ReturnType<typeof setTimeout> | undefined;
	let stopped = false;
	let inFlight = false;
	let rerun = false;

	const schedule = () => {
		if (stopped || inFlight) return;
		clearTimeout(timer);
		timer = setTimeout(() => void tick(), ms);
	};

	const tick = async () => {
		if (stopped) return;
		clearTimeout(timer);
		timer = undefined;
		if (inFlight) {
			rerun = true;
			return;
		}
		if (!document.hidden) {
			inFlight = true;
			try {
				await fn();
			} catch {
				// Errors are surfaced by the caller's own state.
			} finally {
				inFlight = false;
			}
		}
		if (stopped) return;
		if (rerun && !document.hidden) {
			rerun = false;
			void tick();
			return;
		}
		rerun = false;
		schedule();
	};

	const onVisible = () => {
		if (!document.hidden && !stopped) {
			clearTimeout(timer);
			timer = undefined;
			void tick();
		}
	};

	document.addEventListener('visibilitychange', onVisible);
	schedule();
	return () => {
		stopped = true;
		clearTimeout(timer);
		document.removeEventListener('visibilitychange', onVisible);
	};
}
