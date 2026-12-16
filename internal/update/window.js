// The progress window of the updater on macOS (osascript -l JavaScript window.js <run file>...).
// KNOLL_UPDATER_SNAPSHOTS=<dir>: no window; a PNG of each new state, or of each run file when there are several (tests).
ObjC.import('Cocoa');
ObjC.import('QuartzCore');

function run(argv) {
	var path = argv[0];
	var env = $.NSProcessInfo.processInfo.environment;
	var get = function (k) { var v = env.objectForKey(k); return v.isNil() ? '' : v.js; };
	var snaps = get('KNOLL_UPDATER_SNAPSHOTS');
	var look = get('KNOLL_UPDATER_APPEARANCE');
	var app = $.NSApplication.sharedApplication;
	app.setActivationPolicy($.NSApplicationActivationPolicyAccessory);

	var W = 460, PAD = 20, ROW = 19, MAXROWS = 12;
	var win = $.NSWindow.alloc.initWithContentRectStyleMaskBackingDefer(
		$.NSMakeRect(0, 0, W, 200), $.NSWindowStyleMaskTitled, $.NSBackingStoreBuffered, false);
	win.title = 'Knoll';
	// Above the windows of other apps while Knoll is closed, also when the user selects another app.
	win.level = $.NSFloatingWindowLevel;
	win.releasedWhenClosed = false;
	if (look) {
		win.appearance = $.NSAppearance.appearanceNamed(look === 'dark' ? 'NSAppearanceNameDarkAqua' : 'NSAppearanceNameAqua');
	}
	var root = $.NSBox.alloc.initWithFrame($.NSMakeRect(0, 0, W, 200));
	root.boxType = $.NSBoxCustom;
	root.borderWidth = 0;
	root.titlePosition = $.NSNoTitle;
	root.contentViewMargins = $.NSMakeSize(0, 0);
	root.fillColor = $.NSColor.windowBackgroundColor;
	win.contentView = root;

	var label = function (size, bold) {
		var t = $.NSTextField.labelWithString('');
		t.font = bold ? $.NSFont.boldSystemFontOfSize(size) : $.NSFont.systemFontOfSize(size);
		t.textColor = $.NSColor.labelColor;
		t.lineBreakMode = $.NSLineBreakByTruncatingTail;
		root.addSubview(t);
		return t;
	};
	var title = label(15, true);
	var step = label(12, false);
	// The bar of an inactive window draws grey: this bar keeps the accent color.
	var BARW = W - 2 * PAD, BARH = 6;
	var box = function (color, parent) {
		var b = $.NSBox.alloc.initWithFrame($.NSMakeRect(0, 0, BARW, BARH));
		b.boxType = $.NSBoxCustom;
		b.borderWidth = 0;
		b.titlePosition = $.NSNoTitle;
		b.contentViewMargins = $.NSMakeSize(0, 0);
		b.cornerRadius = BARH / 2;
		b.fillColor = color;
		b.wantsLayer = true;
		parent.addSubview(b);
		return b;
	};
	var bar = box($.NSColor.quaternaryLabelColor, root);
	var fill = box($.NSColor.controlAccentColor, bar);
	var sliding = false;
	var setBar = function (percent) {
		if (sliding) { fill.layer.removeAnimationForKey('slide'); sliding = false; }
		var w = BARW * Math.max(0, Math.min(100, percent)) / 100;
		fill.frame = $.NSMakeRect(0, 0, Math.max(w, BARH), BARH);
		fill.hidden = w <= 0;
	};
	// No percent: a part of the bar slides from end to end.
	var slideBar = function () {
		var w = BARW * 0.3;
		fill.frame = $.NSMakeRect((BARW - w) / 2, 0, w, BARH);
		fill.hidden = false;
		if (sliding || snaps) { return; }
		var a = $.CABasicAnimation.animationWithKeyPath('position.x');
		a.fromValue = $(0);
		a.toValue = $(BARW - w);
		a.duration = 1.1;
		a.autoreverses = true;
		a.repeatCount = 1e9;
		a.timingFunction = $.CAMediaTimingFunction.functionWithName($.kCAMediaTimingFunctionEaseInEaseOut);
		fill.layer.addAnimationForKey(a, 'slide');
		sliding = true;
	};
	var rows = [], marks = [], spins = [];
	for (var i = 0; i < MAXROWS; i++) {
		marks.push(label(12, true));
		rows.push(label(12, false));
		var sp = $.NSProgressIndicator.alloc.initWithFrame($.NSMakeRect(0, 0, 14, 14));
		sp.style = $.NSProgressIndicatorStyleSpinning;
		sp.controlSize = $.NSControlSizeSmall;
		sp.indeterminate = true;
		// A snapshot draws the spinner without its animation.
		sp.displayedWhenStopped = !!snaps;
		sp.hidden = true;
		root.addSubview(sp);
		spins.push(sp);
	}
	var detail = label(11, false);
	detail.textColor = $.NSColor.secondaryLabelColor;

	var read = function (p) {
		var s = $.NSString.stringWithContentsOfFileEncodingError(p, $.NSUTF8StringEncoding, null);
		if (s.isNil()) { return null; }
		try { return JSON.parse(s.js); } catch (e) { return null; }
	};
	var mark = { done: '✓', failed: '✕', pending: '·' };
	// Sizes in decimal megabytes, as the app shows them.
	var mb = function (b) { var v = b / 1e6; return v < 100 ? v.toFixed(1) : String(Math.round(v)); };
	var speed = function (b) { var v = b / 1e6; return (v < 10 ? v.toFixed(1) : String(Math.round(v))) + ' MB/s'; };
	var clock = function (s) {
		s = Math.max(0, Math.round(s));
		var h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), ss = ('0' + (s % 60)).slice(-2);
		return h ? h + ':' + ('0' + m).slice(-2) + ':' + ss : m + ':' + ss;
	};
	// "23.4 of 52.2 MB · 6.1 MB/s · 0:05 left" for a download step; "" for other steps.
	var numbers = function (p, s) {
		if (!s || !s.bytes_total) { return ''; }
		var parts = [mb(s.bytes_done || 0) + ' of ' + mb(s.bytes_total) + ' MB'];
		if ((s.bytes_done || 0) < s.bytes_total) {
			if (p.bytes_per_sec) { parts.push(speed(p.bytes_per_sec)); }
			if (p.eta_sec) { parts.push(clock(p.eta_sec) + ' left'); }
		}
		return parts.join(' · ');
	};
	// lines: the lines of the step text; withBar: room for the bar.
	var layout = function (n, lines, withBar) {
		var stepH = 18 * lines, barH = withBar ? 10 + 16 : 0;
		var h = PAD + 22 + 6 + stepH + barH + 12 + n * ROW + 6 + 16 + PAD;
		var y = h - PAD - 22;
		title.frame = $.NSMakeRect(PAD, y, W - 2 * PAD, 22);
		y -= 6 + stepH;
		step.frame = $.NSMakeRect(PAD, y, W - 2 * PAD, stepH);
		y -= barH;
		bar.frame = $.NSMakeRect(PAD, y + (16 - BARH) / 2, BARW, BARH);
		y -= 12;
		for (var i = 0; i < MAXROWS; i++) {
			y -= i < n ? ROW : 0;
			marks[i].frame = $.NSMakeRect(PAD, y, 16, ROW);
			rows[i].frame = $.NSMakeRect(PAD + 18, y, W - 2 * PAD - 18, ROW);
			spins[i].frame = $.NSMakeRect(PAD, y + 3, 14, 14);
			marks[i].hidden = rows[i].hidden = i >= n;
		}
		detail.frame = $.NSMakeRect(PAD, PAD, W - 2 * PAD, 16);
		win.setContentSize($.NSMakeSize(W, h));
		root.frame = $.NSMakeRect(0, 0, W, h);
	};
	var show = function (f) {
		var r = f.run, p = r.progress || {}, steps = (p.steps || []).slice(0, MAXROWS);
		var running = r.state === 'running';
		var failed = r.state === 'failed' || r.state === 'rolled_back';
		var active = null;
		for (var i = 0; i < steps.length; i++) {
			if (steps[i].state === 'active') { active = steps[i]; }
		}
		title.stringValue = running ? 'Updating Knoll to v' + r.to : (r.state === 'succeeded' ? 'Knoll v' + r.to : 'Knoll v' + r.from);
		var nums = running ? numbers(p, active) : '';
		step.stringValue = running ? (p.step || '') + (nums ? ' — ' + nums : '') : (r.result || '');
		step.textColor = failed ? $.NSColor.systemRedColor : $.NSColor.labelColor;
		// The reason of a failure gets two lines.
		step.maximumNumberOfLines = failed ? 2 : 1;
		step.lineBreakMode = failed ? $.NSLineBreakByWordWrapping : $.NSLineBreakByTruncatingTail;
		step.cell.truncatesLastVisibleLine = true;
		// The bar slides while the active step has no percent (brew update, the install).
		var known = !running || !active || active.bytes_total > 0 || /\s\d+%$/.test(p.step || '');
		if (known) {
			setBar(running ? (p.percent || 0) : 100);
		} else {
			slideBar();
		}
		bar.hidden = !running && r.state !== 'succeeded';
		for (var i = 0; i < MAXROWS; i++) {
			var s = steps[i];
			var spin = !!s && s.state === 'active' && running;
			spins[i].hidden = !spin;
			if (spin) { spins[i].startAnimation(null); } else { spins[i].stopAnimation(null); }
			if (!s) { continue; }
			var color = s.state === 'pending' ? $.NSColor.secondaryLabelColor : (s.state === 'failed' ? $.NSColor.systemRedColor : $.NSColor.labelColor);
			marks[i].stringValue = spin ? '' : (mark[s.state] || '·');
			marks[i].textColor = color;
			rows[i].stringValue = s.label;
			rows[i].textColor = color;
		}
		var log = (r.log || []).filter(function (l) { return !/^[#=\-\s]*[\d.]+%$/.test(l); });
		detail.stringValue = running && log.length ? log[log.length - 1] : '';
		var lines = failed && step.cell.cellSizeForBounds($.NSMakeRect(0, 0, W - 2 * PAD, 200)).height > 20 ? 2 : 1;
		layout(steps.length, lines, !bar.hidden);
	};
	var snap = function (file) {
		var v = root;
		v.layoutSubtreeIfNeeded;
		var rep = v.bitmapImageRepForCachingDisplayInRect(v.bounds);
		v.cacheDisplayInRectToBitmapImageRep(v.bounds, rep);
		var data = rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG, $());
		data.writeToFileAtomically(snaps + '/' + file + (look ? '-' + look : '') + '.png', true);
	};
	var stateName = function (f) {
		if (f.run.state !== 'running') { return f.run.state; }
		return f.run.progress.steps.filter(function (s) { return s.state === 'active'; }).map(function (s) { return s.id; }).join('+') || 'start';
	};

	app.finishLaunching;
	if (snaps && argv.length > 1) {
		for (var a = 0; a < argv.length; a++) {
			var g = read(argv[a]);
			if (!g) { continue; }
			show(g);
			snap(argv[a].replace(/^.*\//, '').replace(/\.json$/, ''));
		}
		return '';
	}
	var first = read(path);
	if (first) { show(first); } else { layout(0, 1, true); }
	// Key and in front: an inactive window draws grey text and a grey bar. The app is a
	// background process, so it asks for the focus once now and once when Knoll has quit.
	var focus = function () {
		win.makeKeyAndOrderFront(null);
		win.orderFrontRegardless;
		app.activateIgnoringOtherApps(true);
	};
	if (!snaps) {
		win.center;
		focus();
	}
	var refocused = !!snaps, last = '', ended = 0, n = 0, start = Date.now();
	while (Date.now() - start < 30 * 60 * 1000) {
		if (snaps) {
			$.NSThread.sleepForTimeInterval(0.1);
		} else {
			var ev = app.nextEventMatchingMaskUntilDateInModeDequeue($.NSEventMaskAny, $.NSDate.dateWithTimeIntervalSinceNow(0.25), $.NSDefaultRunLoopMode, true);
			if (!ev.isNil()) { app.sendEvent(ev); }
		}
		var f = read(path);
		if (!f) { continue; }
		if (!refocused && !(f.run.progress.steps || []).some(function (s) { return s.id === 'wait' && s.state !== 'done'; })) {
			// Knoll quit: macOS gave the focus to another app. Ask for it one more time.
			refocused = true;
			if (!app.active) { focus(); }
		}
		var key = JSON.stringify([f.run.state, (f.run.progress.steps || []).map(function (s) { return s.state; }), snaps ? '' : f.run.progress.step,
			snaps ? 0 : f.run.progress.bytes_done || 0]);
		if (key !== last) {
			last = key;
			show(f);
			if (snaps) { snap(('00' + n++).slice(-3) + '-' + stateName(f)); }
		}
		if (f.run.state !== 'running') {
			if (!ended) { ended = Date.now(); }
			if (Date.now() - ended > (snaps ? 300 : 4000)) { break; }
		}
	}
	win.orderOut(null);
	return '';
}
