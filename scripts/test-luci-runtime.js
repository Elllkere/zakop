'use strict';
// Exercise the LuCI helper without a router or browser.
const assert = require('node:assert/strict');
const fs = require('node:fs');
String.prototype.format = function(...args) {
	let index = 0;
	return this.replace(/%[sd]/g, () => String(args[index++]));
};
const source = fs.readFileSync('embedded/files/www/luci-static/resources/zakop/ui.js', 'utf8');

function fixture(pending) {
	const calls = [], modals = [], links = [ 'general', 'outbounds', 'rules', 'clients', 'providers', 'advanced', 'logs', 'debug' ].map(name => ({
		getAttribute: () => '/cgi-bin/luci/admin/services/zakop/' + name,
		childNodes: [ { nodeType: 1, icon: true }, { nodeType: 3, textContent: 'English' } ],
		style: {}
	}));
	let status = 0, reloaded = false;
	const api = {
		changes: async () => pending,
		apply: async timeout => { calls.push(['apply', timeout]); },
		get: () => 'custom', unload: () => {}, load: async () => {}
	};
	const exec = async (path, args) => {
		calls.push(args);
		if (args[0] === 'start') return { code: 0, stdout: 'job.ab12\n' };
		if (args[0] === 'status-direct') return { code: 0, stdout: (++status === 1 ? 'running\n' : 'exit:0\n') + 'result\n\n__ZAKOP_JOB_STDERR__\n' };
		return { code: 0 };
	};
	const fsApi = { exec, exec_direct: async (path, args) => {
		const result = await exec(path, args);
		if (result.code) throw Error('command failed');
		return result.stdout || '';
	} };
	const ui = { showModal: (...args) => modals.push(args), changes: { init: async () => {} } };
	const window = { setTimeout: fn => fn(), location: { reload: () => { reloaded = true; } } };
	const document = { getElementById: () => true, querySelectorAll: () => links };
	const helper = new Function('baseclass', 'fs', 'ui', 'uci', 'rpc', 'zakopI18n', 'window', 'document', 'E', source)(
		{ extend: obj => obj }, fsApi, ui, api, { declare: () => async () => { calls.push(['commit']); } },
		{ translate: text => 'RU:' + text }, window, document, (...args) => args);
	return { helper, calls, modals, links, api, fsApi, get reloaded() { return reloaded; } };
}

function dnsListenerOptions() {
	const source = fs.readFileSync('embedded/files/www/luci-static/resources/view/zakop/advanced.js', 'utf8');
	const page = new Function('form', 'uci', 'view', 'zakopI18n', 'zakopUI', source);
	function fields(values) {
		const names = [];
		class Map {
			section() { return { option(type, name) { names.push(name); return {}; } }; }
			render() { return names.filter(name => /^(core|singbox)_/.test(name)); }
		}
		return page({ Map }, { get: (config, section, key) => values[key] }, { extend: obj => obj },
			{ translate: text => text }, { syncRulesTab() {} }).render();
	}
	const current = ['core_dns_fakeip', 'core_dns_real_direct', 'core_dns_real_proxy'];
	assert.deepEqual(fields({}), current);
	const old = { singbox_bin: '/unused', singbox_dns: '127.0.0.1:12300', singbox_dns_real_proxy: '127.0.0.1:12301' };
	assert.deepEqual(fields(old), ['singbox_dns', 'core_dns_real_direct', 'singbox_dns_real_proxy']);
	old.singbox_dns_fakeip = '127.0.0.1:12302';
	assert.equal(fields(old)[0], 'singbox_dns_fakeip');
	old.core_dns_fakeip = '127.0.0.1:12303';
	assert.equal(fields(old)[0], 'core_dns_fakeip');
}

async function xrayUpdates() {
	const source = fs.readFileSync('embedded/files/www/luci-static/resources/view/zakop/general.js', 'utf8');
	const button = { classList: { toggle() {} } }, latest = {}, status = {}, modals = [];
	const document = { getElementById: id => ({ querySelector: () =>
		id.endsWith('_zakop_update') ? button : id.endsWith('_latest_version') ? latest : status }) };
	const helper = fixture({}).helper;
	let response, reloads = 0, upgrades = 0;
	const view = new Function('view', 'zakopUI', 'zakopI18n', 'fs', 'ui', 'document', 'window', 'L', 'E', source)(
		{ extend: obj => obj }, helper, { translate: s => s }, { exec: async path => {
			assert.equal(path, '/usr/share/zakop/check-version.sh');
			return response;
		} }, { showModal: (...args) => modals.push(args) }, document,
		{ setTimeout: fn => fn(), location: { reload() { reloads++; } } },
		{ bind: (fn, ctx) => fn.bind(ctx) }, (...args) => args);
	view.map = {};
	view.updateOption = {};
	view.updateState = {};
	response = { code: 1 };
	await view.refreshUpdateState();
	assert.equal(button.disabled, true);
	assert.equal(status.textContent, 'Xray release unavailable');
	response = { code: 0, stdout: 'current=v2.5.0-xray\nlatest=v2.6.1-xray\nstatus=available\n' };
	view.map.readonly = true;
	await view.refreshUpdateState();
	assert.equal(button.disabled, true);
	view.map.readonly = false;
	await view.refreshUpdateState();
	assert.equal(button.disabled, false);
	assert.equal(view.updateOption.readonly, false);
	assert.equal(latest.textContent, 'v2.6.1-xray');
	helper.runJob = async action => {
		assert.equal(action, 'upgrade');
		return ++upgrades == 1 ? { code: 1, stderr: 'previous zakop installation restored' } : { code: 0 };
	};
	await view.handleUpgrade();
	assert.match(JSON.stringify(modals.at(-1)), /previous zakop installation restored/);
	assert.equal(reloads, 0);
	await view.handleUpgrade();
	assert.equal(reloads, 1);
	assert.equal(upgrades, 2);
}

async function compatibility() {
	const { helper, api, fsApi } = fixture({});
	const entries = [
		{ '.name': 'bad', type: 'vless', insecure: '1' },
		{ '.name': 'old', type: 'trojan', transport: 'ws' },
		{ '.name': 'grpc', type: 'vless', transport: 'grpc' },
		{ '.name': 'upgrade', type: 'vless', transport: 'httpupgrade' },
		{ '.name': 'se-hyst', type: 'hysteria2', import_ignored: 'fp' },
		{ '.name': 'se-vless', type: 'vless', reality: '1', import_ignored: 'support-x25519mlkem768' },
		{ '.name': 'mixed', type: 'hysteria2', import_ignored: 'fp, mux' },
		{ '.name': 'partial', import_ignored: 'mux, unknown', imported: '1', import_checked: '1' },
		{ '.name': 'legacy', imported: '1' }, { '.name': 'ok', transport: 'xhttp' },
		{ '.name': 'auto1', type: 'balancer', label: 'First group' },
		{ '.name': 'auto2', type: 'balancer' }
	];
	api.load = async () => {};
	api.sections = (conf, type, cb) => (type === 'outbound' ? entries :
		[{ '.name': 'pool', outbound: ['old', 'bad', 'partial'] },
		 { '.name': 'main_pool', outbound: ['old', 'partial'] }]).forEach(s => cb(s, s['.name']));
	fsApi.exec = async (path, args) => {
		assert.equal(path, '/usr/bin/zakopd');
		assert.deepEqual(args, ['outbounds', 'compatibility']);
		return { code: 0, stdout: JSON.stringify({ bad: 'allowInsecure', auto2: { shared_with: 'auto1', connectivity_ignored: true } }) };
	};
	await helper.loadOutbounds();
	assert.match(helper.outboundValidation('bad'), /allowInsecure/);
	assert.equal(helper.outboundValidation('auto2'), true);
	assert.match(helper.outboundNotice('auto2').text, /pingConfig of First group/);
	assert.match(helper.outboundNotice('auto2').text, /Skipped connectivity/);
	assert.match(helper.outboundValidation('pool'), /allowInsecure/);
	for (const [tag, title] of [['old', 'Trojan, WebSocket'], ['grpc', 'gRPC'], ['upgrade', 'HTTPUpgrade']]) {
		assert.equal(helper.outboundNotice(tag).text, 'RU:Deprecated');
		assert.equal(helper.outboundNotice(tag).title, title);
		assert.equal(helper.outboundValidation(tag), true);
	}
	for (const tag of ['se-hyst', 'se-vless']) {
		assert.equal(helper.outboundNotice(tag), undefined);
		assert.equal(helper.outboundValidation(tag), true);
	}
	assert.match(helper.outboundNotice('mixed').text, /ignored mux$/);
	assert.match(helper.outboundNotice('partial').text, /ignored mux/);
	assert.match(helper.outboundNotice('legacy').text, /Old import/);
	assert.equal(helper.outboundNotice('main_pool'), undefined);
	for (const tag of ['old','partial','legacy','ok']) assert.equal(helper.outboundValidation(tag), true);
	const fields = fs.readFileSync('embedded/files/www/luci-static/resources/zakop/ruleform.js', 'utf8');
	const choices = new Function('uci','zakopI18n','zakopUI',fields.slice(0, fields.indexOf('return baseclass.extend')) +
		'return { firstOutboundTag, outboundTagExists, addOutboundChoices };')(api, { translate: s => s }, helper);
	const labels = {};
	const select = {
		value: (k, label) => { labels[k] = label; },
		renderWidget(sid, index, cfgvalue) {
			const options = Object.keys(labels).map(value => ({ value, disabled: false, selected: value === cfgvalue, style: {} }));
			return { querySelector: name => name === 'select' ? { options } : null };
		}
	};
	choices.addOutboundChoices(select);
	assert.equal(choices.firstOutboundTag(), 'old');
	assert.equal(select.default, 'old');
	assert.equal(choices.outboundTagExists('bad'), true);
	for (const tag of Object.keys(labels))
		assert.equal(labels[tag], ['pool', 'main_pool'].includes(tag) ? 'Pool: ' + tag : tag === 'auto1' ? 'First group' : tag);
	for (const current of ['bad', 'partial', 'main_pool']) {
		const options = select.renderWidget('rule', 0, current).querySelector('select').options;
		assert.deepEqual(options.filter(o => o.selected).map(o => o.value), [current]);
		assert.deepEqual(options.filter(o => o.disabled).map(o => o.value), ['bad', 'pool']);
		assert.ok(options.filter(o => o.disabled).every(o => o.style.color === 'GrayText'));
	}
	const members = entries.map(s => ({
		attrs: { 'data-value': s['.name'] }, style: {},
		getAttribute(key) { return this.attrs[key]; },
		setAttribute(key, value) { this.attrs[key] = value; }
	}));
	const list = { renderWidget: () => ({
		querySelector: () => null,
		querySelectorAll: selector => selector === 'li[data-value]' ? members : [],
		addEventListener(name, fn) { this[name] = fn; }
	}) };
	helper.disableUnsupportedChoices(list);
	const widget = list.renderWidget();
	assert.equal(members[0].attrs['aria-disabled'], 'true');
	assert.ok(members.slice(1).every(item => !('unselectable' in item.attrs)));
	delete members[0].attrs.unselectable;
	widget['cbi-dynlist-change']();
	assert.equal(members[0].attrs.unselectable, '');
	fsApi.exec = async () => { throw Error('unavailable'); };
	await helper.loadOutbounds();
	assert.match(helper.outboundNotice('ok').text, /check failed/);
}

function balancerCards() {
	const source = fs.readFileSync('embedded/files/www/luci-static/resources/zakop/outboundcards.js', 'utf8');
	const servers = new Function('zakopI18n', 'zakopUI', source.split('return baseclass.extend')[0] + 'return servers;')({ translate: s => s }, fixture({}).helper);
	const profile = JSON.parse(fs.readFileSync('internal/xray/testdata/happ.json', 'utf8'))[0];
	const balancer = profile.routing.balancers[0];
	profile.outbounds[0].streamSettings.xhttpSettings.extra.downloadSettings = { address: 'down.test', port: 9443 };
	for (const selector of [ ['eu', 'eu1'], 'eu' ]) {
		const rows = servers({ balancer: { ...balancer, selector }, outbounds: profile.outbounds });
		assert.deepEqual(rows, ['a.test:443 · eu1 · Download via down.test:9443', 'b.test:8443 · backup · Fallback · Deprecated (Trojan)']);
		const closed = servers({ balancer: { ...balancer, selector, fallbackTag: 'stop' },
			outbounds: profile.outbounds.concat({ tag: 'stop', protocol: 'blackhole' }) });
		assert.deepEqual(closed, [rows[0]]);
	}
}

async function subscriptions() {
	const sections = [], calls = [];
	class Map {
		section(type, name) {
			const section = { type, name, options: [], option(type, name) {
				const option = { type, option: name, map: this.map, choices: [], value(v) { this.choices.push(v); }, dependencies: [], depends(...args) { this.dependencies.push(args); } };
				option.keylist = option.choices;
				this.options.push(option);
				return option;
			} };
			section.map = this;
			sections.push(section);
			return section;
		}
		render() {}
		async load() { calls.push('parent.load'); }
		async reset() { calls.push('parent.reset'); }
	}
	const source = fs.readFileSync('embedded/files/www/luci-static/resources/view/zakop/outbounds.js', 'utf8');
	let completeUpdate;
	const notifications = [];
	const buttons = [ 'new_sub', 'other_sub' ].map(name => ({
		getAttribute: () => name, classList: { toggle() {} }, disabled: false
	}));
	const doc = { querySelectorAll: () => buttons, querySelector: () => null };
	const helper = {
		disableUnsupportedChoices() {},
		loadOutbounds: async () => {},
		syncRulesTab() {},
		runJob: async (name, args) => {
			calls.push(name + ':' + args[0]);
			return new Promise(resolve => { completeUpdate = resolve; });
		},
		restart: async () => calls.push('restart'),
		notify: (message, severity) => notifications.push([message, severity])
	};
	const stored = {};
	const page = new Function('view', 'fs', 'form', 'ui', 'uci', 'zakopI18n', 'zakopUI', 'outboundCards', 'L', 'E', 'document', source)(
		{ extend: obj => obj }, {}, { Map, GridSection: function() {} },
		{ hideModal: () => calls.push('hide') },
		{ get: (_, id, key) => stored[key], unset: (_, id, key) => delete stored[key],
			sections: () => [{ '.name': 'other_sub' }], unload: () => calls.push('unload') }, { translate: text => text }, helper, {},
		{ bind: (fn, self) => fn.bind(self), toArray: value => value || [] }, () => ({}), doc);
	page.render();
	const sub = sections.find(section => section.name === 'subscription');
	assert.equal(sub.options.some(option => option.option === 'enabled'), false);
	assert.notEqual(sub.options.find(option => option.option === 'url').editable, true);
	assert.equal(sub.options.find(option => option.option === 'auto_update').editable, true);
	assert.equal(sub.options.find(option => option.option === 'update_minute').default, '0');
	const update = sub.options.find(option => option.option === '_update');
	page.handleSaveCommitConfig = async () => calls.push('commit');
	const modalMap = { save: async () => calls.push('modal.save') };
	const pending = update.onclick.call({ map: modalMap }, {}, 'new_sub');
	assert.equal(buttons[0].textContent, 'Updating…');
	assert.ok(buttons.every(button => button.disabled));
	await page.handleSubscriptionUpdate('other_sub');
	await new Promise(resolve => setImmediate(resolve));
	assert.deepEqual(calls, ['modal.save', 'parent.load', 'parent.reset', 'hide', 'commit', 'subscriptions:new_sub']);
	completeUpdate({ code: 0 });
	await pending;
	assert.deepEqual(calls.slice(-4), ['restart', 'unload', 'parent.load', 'parent.reset']);
	assert.deepEqual(notifications, [['Subscription "new_sub" updated.', 'success']]);
	const warning = 'Skipped 1: #2: unsupported Shadowsocks method for Xray';
	helper.runJob = async () => ({ code: 0, stderr: warning });
	await page.handleSubscriptionUpdate('new_sub');
	assert.equal(notifications.at(-1)[1], 'warning');
	assert.ok(notifications.at(-1)[0].includes(warning));
	await page.handleSubscriptionUpdateAll();
	assert.ok(notifications.at(-1)[0].includes('other_sub'));
	assert.ok(notifications.at(-1)[0].includes(warning));
	assert.ok(buttons.every(button => !button.disabled));
	calls.length = 0;
	await update.onclick.call({ map: { save: async () => { throw Error('invalid URL'); } } }, {}, 'new_sub');
	assert.deepEqual(calls, []);
	assert.deepEqual(notifications.at(-1), ['invalid URL', 'danger']);
	assert.ok(buttons.every(button => !button.disabled));

	const field = name => sections.flatMap(s => s.options).find(o => o.option === name);
	assert.ok(field('utls_fingerprint').choices.includes('edge'));
	assert.ok(field('utls_fingerprint').dependencies.some(([k, v]) => k === 'type' && v === 'hysteria2'));
	const legacy = ['insecure', 'ech', 'ech_config', 'ech_config_path', 'websocket_early_data', 'websocket_early_data_header'];
	const transport = field('transport');
	for (const name of legacy) assert.equal(field(name), undefined);
	assert.deepEqual(field('packet_encoding').choices, ['', 'xudp']);
	assert.deepEqual(field('method').choices.filter(Boolean), [
		'2022-blake3-aes-128-gcm', '2022-blake3-aes-256-gcm', '2022-blake3-chacha20-poly1305',
		'aes-128-gcm', 'aes-256-gcm', 'chacha20-ietf-poly1305', 'xchacha20-ietf-poly1305'
	]);
	Object.assign(stored, { method: 'rc4-md5', tls_insecure: '1', ech: '1', ech_config_path: 'file',
		websocket_early_data: '2048', packet_encoding: 'packetaddr', xray_ech: 'native' });
	assert.equal(field('method').cfgvalue('node'), '');
	field('packet_encoding').remove('node');
	field('_clear_legacy').write('node', '0');
	assert.equal(stored.packet_encoding, 'packetaddr');
	assert.equal(stored.tls_insecure, '1');
	field('_clear_legacy').write('node', '1');
	assert.deepEqual(stored, { method: 'rc4-md5', xray_ech: 'native' });
	stored.method = 'aead_aes_128_gcm';
	assert.equal(field('method').cfgvalue('node'), 'aes-128-gcm');
	assert.ok(transport.choices.includes('xhttp'));
	assert.equal(transport.choices.includes('quic'), false);
	transport.formvalue = () => 'xhttp';
	assert.equal(field('xray_mode').validate('node', 'packet-up'), true);
	assert.notEqual(field('xray_mode').validate('node', 'multi'), true);
	transport.formvalue = () => 'grpc';
	assert.equal(field('xray_mode').validate('node', 'multi'), true);
	for (const name of ['xray_finalmask', 'xhttp_extra']) {
		assert.equal(field(name).validate('node', '{}'), true);
		assert.notEqual(field(name).validate('node', '[]'), true);
		assert.notEqual(field(name).validate('node', 'invalid'), true);
	}
}

async function clientForms() {
	const root = 'embedded/files/www/luci-static/resources/';
	const source = fs.readFileSync(root + 'view/zakop/clients.js', 'utf8');
	const fields = fs.readFileSync(root + 'zakop/ruleform.js', 'utf8');
	const shared = { '.name': 'rule0', name: 'YouTube', rule_id: 'youtube' };
	const rules = {
		override: { override: 'youtube', name: 'Old override label' },
		custom: { name: 'Laptop only' }
	};
	const sections = {};
	const api = {
		get: (_conf, sid, key) => rules[sid]?.[key],
		sections: (_conf, type, cb) => {
			const rows = type === 'rule' ? [shared] : [];
			if (cb) rows.forEach(row => cb(row, row['.name']));
			return rows;
		}
	};
	const tag = (name, attrs, children) => ({ name, attrs, children });
	function GridSection(sectiontype) {
		this.sectiontype = sectiontype;
		this.children = [];
	}
	GridSection.prototype.option = function(type, option, title, description) {
		const field = { type, option, title, description, value() {},
			depends(...args) { this.dependency = args; } };
		this.children.push(field);
		return field;
	};
	GridSection.prototype.load = async function() {};
	function Value() {}
	const attributes = {};
	Value.prototype.renderWidget = () => ({
		matches: selector => selector === 'input',
		setAttribute: (key, value) => { attributes[key] = value; }
	});
	const form = { GridSection, Value, ListValue: function() {}, Flag: function() {},
		Map: class {
			section(Type, name) { return sections[name] = new Type(name); }
			render() {}
		}
	};
	const translation = { translate: text => text };
	const hints = {
		'02:00:00:00:00:01': { ipv4: ['192.168.8.20'] },
		'02:00:00:00:00:02': { ipaddrs: ['192.168.8.20', '192.168.8.21', 'fd00::2'], name: 'Laptop' },
		'02:00:00:00:00:03': { ipv6: ['fd00::3'] }
	};
	let available = true;
	const rpc = { declare: spec => {
		assert.equal(spec.method, 'getHostHints');
		return async () => {
			if (!available) throw Error('RPC unavailable');
			return hints;
		};
	} };
	const validation = { parseIPv4: ip => /^([0-9]+\.){3}[0-9]+$/.test(ip) ? ip.split('.').map(Number) : null };
	const L = { toArray: value => value == null ? [] : Array.isArray(value) ? value : [value] };
	const uiHelper = { syncRulesTab() {}, disableUnsupportedChoices() {} };
	const ruleForm = new Function('baseclass', 'form', 'uci', 'zakopI18n', 'zakopUI', fields)({ extend: obj => obj }, form, api, translation, uiHelper);
	const page = new Function('rpc', 'form', 'uci', 'view', 'validation', 'zakopI18n', 'zakopUI', 'ruleForm', 'L', 'E', source)(
		rpc, form, api, { extend: obj => obj }, validation, translation, uiHelper, ruleForm, L, tag);
	page.render();
	const grid = sections.client_rule;
	await grid.load();
	const columns = grid.children.filter(option => !option.modalonly);
	assert.deepEqual(columns.slice(0, 2).map(option => option.title), ['Enabled', 'Name']);
	assert.equal(columns.some(option => option.option === 'override'), false);
	assert.equal(columns[1].cfgvalue('override'), 'YouTube');
	assert.equal(columns[1].cfgvalue('custom'), 'Laptop only');
	assert.equal(columns[1].modalonly, false);
	assert.deepEqual(grid.children.find(option => option.option === 'name').dependency, ['override', '-']);
	shared.name = 'YouTube renamed';
	await grid.load();
	assert.equal(columns[1].cfgvalue('override'), 'YouTube renamed');

	const ip = { option: 'ip', cbid: () => 'ip-field' };
	await sections.client.addModalOptions({ children: [ip] });
	const suggestions = ip.renderWidget('client').children[1];
	assert.equal(attributes.list, 'ip-field-devices');
	assert.deepEqual(suggestions.children.map(option => option.attrs), [
		{ value: '192.168.8.20', label: 'Laptop · 02:00:00:00:00:02' },
		{ value: '192.168.8.21', label: 'Laptop · 02:00:00:00:00:02' }
	]);
	available = false;
	const manual = { option: 'ip' };
	await sections.client.addModalOptions({ children: [manual] });
	assert.equal(manual.renderWidget, undefined);
}

function ruleBackups() {
	const root = 'embedded/files/www/luci-static/resources/';
	const fields = fs.readFileSync(root + 'zakop/ruleform.js', 'utf8');
	const source = fs.readFileSync(root + 'zakop/rulebackup.js', 'utf8');
	const translation = { translate: text => text };
	let next = 0;
	let sections = [
		{ '.name': 'client', '.type': 'client', ip: '192.168.8.20' },
		{ '.name': 'old_node', '.type': 'outbound', type: 'vless', server: 'node.example', port: '443', uuid: 'secret', label: 'Poland' },
		{ '.name': 'old_provider', '.type': 'provider', type: 'ip', label: 'Networks', url: 'https://example.com?token=secret' },
		{ '.name': 'rule0', '.type': 'rule', rule_id: 'youtube', name: 'YouTube', action: 'proxy', outbound: 'old_node', domain_equals: ['youtube.com'] },
		{ '.name': 'rule1', '.type': 'client_rule', client_ip: '192.168.8.20', override: 'youtube', name: 'Laptop YouTube', action: 'block' },
		{ '.name': 'rule2', '.type': 'client_rule', client_ip: '192.168.8.20', name: 'Laptop IP rule', action: 'proxy', outbound: 'old_node',
			ip_input: 'provider', ip_provider: ['old_provider'], proto: ['tcp'], dst_port: ['443'] }
	];
	const api = {
		sections: (conf, type, cb) => sections.filter(section => section['.type'] === type).map(section => {
			if (cb) cb(section, section['.name']);
			return section;
		}),
		get: (conf, sid, key) => {
			const section = sections.find(section => section['.name'] === sid);
			return key ? section?.[key] : section;
		},
		add: (conf, type) => {
			const sid = 'added' + (++next);
			sections.push({ '.name': sid, '.type': type });
			return sid;
		},
		set: (conf, sid, key, value) => { api.get(conf, sid)[key] = value; },
		remove: (conf, sid) => { sections = sections.filter(section => section['.name'] !== sid); }
	};
	const ruleForm = new Function('baseclass', 'form', 'uci', 'zakopI18n', fields)({ extend: obj => obj }, {}, api, translation);
	const transfer = new Function('uci', 'zakopI18n', 'ruleForm', source.slice(0, source.indexOf('return baseclass.extend')) +
		'return { exportRulesJSON, parseImportedRules, replaceRules };')(api, translation, ruleForm);
	const text = transfer.exportRulesJSON();
	assert.doesNotMatch(text, /secret/);
	const exported = JSON.parse(text);
	assert.equal(exported.rules[0].outbound, 'old_node');
	assert.equal(exported.client_rules[0].override, 'youtube');
	assert.equal(exported.client_rules[0].name, 'YouTube');
	api.get('zakop', 'old_node')['.name'] = 'new_node';
	api.get('zakop', 'old_provider')['.name'] = 'new_provider';

	const remapped = transfer.parseImportedRules(text);
	assert.equal(remapped.rules[0].outbound, 'new_node');
	assert.equal(remapped.clientRules[0].action, 'block');
	assert.deepEqual(remapped.clientRules[1].ip_provider, ['new_provider']);
	assert.deepEqual(remapped.warnings, []);
	transfer.replaceRules(remapped);
	assert.equal(api.sections('zakop', 'rule')[0].rule_id, 'youtube');
	assert.equal(api.sections('zakop', 'client_rule')[0].override, 'youtube');
	assert.equal(api.sections('zakop', 'client_rule')[0].name, undefined);
	assert.notEqual(api.sections('zakop', 'client_rule')[1].outbound, 'old_node');

	api.remove('zakop', 'new_node');
	api.remove('zakop', 'new_provider');
	const missing = transfer.parseImportedRules(text);
	assert.equal(missing.rules[0].action, 'direct');
	assert.equal(missing.rules[0].outbound, 'direct');
	assert.equal(missing.clientRules[1].dst_port, undefined);
	assert.equal(missing.clientRules[1].proto, undefined);
	assert.match(missing.warnings.join('\n'), /old_node.*not found/);
	assert.match(missing.warnings.join('\n'), /old_provider.*not found/);

	transfer.replaceRules(transfer.parseImportedRules(JSON.stringify({ version: 1, rules: [{ name: 'YouTube' }] })));
	assert.equal(api.sections('zakop', 'client_rule').length, 2);
	assert.equal(api.sections('zakop', 'rule')[0].rule_id, 'youtube');
}

async function providerUpdates() {
	const source = fs.readFileSync('embedded/files/www/luci-static/resources/view/zakop/providers.js', 'utf8');
	const calls = [];
	const uci = { sections: (config, type, cb) => ['one', 'bad', 'two'].forEach(id => cb({ '.name': id }, id)) };
	const helper = { runJob: async (job, args = []) => {
		calls.push([job, ...args]);
		return args[0] === 'bad' ? { code: 1, stderr: 'failed' } : { code: 0 };
	} };
	const page = new Function('view', 'uci', 'zakopUI', 'zakopI18n', 'L', 'window', source)(
		{ extend: v => v }, uci, helper, { translate: s => s }, { bind: (fn, ctx) => fn.bind(ctx) },
		{ location: { reload: () => calls.push(['reload']) } });
	page.handleSaveCommitConfig = async () => calls.push(['save']);
	page.setProviderUpdateAllButton = () => {};
	await page.handleProviderUpdate('one');
	assert.deepEqual(calls.splice(0), [['save'], ['providers', 'one'], ['reload']]);
	assert.deepEqual(await page.handleProviderUpdateAll(), [{ name: 'bad', error: 'failed' }]);
	assert.deepEqual(calls, [['save'], ['providers-defer', 'one'], ['providers-defer', 'bad'],
		['providers-defer', 'two'], ['providers-apply']]);
}

(async () => {
	const empty = fixture({});
	await empty.helper.applyAndRestart();
	assert.equal(empty.calls.some(call => call[0] === 'apply'), false);
	assert.equal(empty.reloaded, true);
	const pending = fixture({ zakop: [['set', 'main', 'enabled', '1']] });
	await pending.helper.applyAndRestart();
	assert.deepEqual(pending.calls[0], ['apply', 60]);
	assert.equal(pending.reloaded, true);
	const failed = fixture({ zakop: [['set']] });
	failed.api.apply = async () => { throw Error('permission denied'); };
	await failed.helper.applyAndRestart();
	assert.equal(failed.reloaded, false);
	assert.equal(failed.calls.some(call => call[0] === 'start'), false);
	assert.match(JSON.stringify(failed.modals), /permission denied/);
	const job = fixture({}), snapshots = [];
	assert.deepEqual(await job.helper.runJob('latency', [], text => snapshots.push(text)), { code: 0, stdout: 'result\n', stderr: '' });
	assert.equal(snapshots.length, 2);
	assert.equal(job.calls.at(-1)[0], 'remove');
	job.helper.syncRulesTab();
	assert.equal(job.links[0].childNodes[1].textContent, 'RU:General');
	assert.equal(job.links[0].childNodes[0].icon, true);
	const retry = fixture({});
	const direct = retry.fsApi.exec_direct;
	let failures = 0;
	retry.fsApi.exec_direct = async (path, args) => {
		if (args[0] === 'status-direct' && failures++ < 2) throw Error('XHR request timed out');
		return direct(path, args);
	};
	await retry.helper.runJob('latency');
	assert.equal(retry.calls.filter(call => call[0] === 'start').length, 1);
	assert.equal(retry.calls.at(-1)[0], 'remove');
	const unavailable = fixture({});
	unavailable.fsApi.exec_direct = async (_path, args) => {
		if (args[0] === 'start') return 'job.ab12';
		throw Error('XHR request timed out');
	};
	await assert.rejects(unavailable.helper.runJob('latency'), /Reading background task status failed: XHR request timed out/);
	const failedStart = fixture({});
	failedStart.fsApi.exec_direct = async () => { throw Error('XHR request timed out'); };
	await assert.rejects(failedStart.helper.runJob('latency'), /Starting background task failed: XHR request timed out/);
	const unchanged = fixture({});
	await unchanged.helper.commitConfig();
	assert.equal(unchanged.calls.some(call => call[0] === 'commit'), false);
	const changed = fixture({ zakop: [['set', 'main', 'enabled', '1']] });
	await changed.helper.commitConfig();
	assert.equal(changed.calls.filter(call => call[0] === 'commit').length, 1);
	dnsListenerOptions();
	await xrayUpdates();
	await compatibility();
	balancerCards();
	await subscriptions();
	await providerUpdates();
	await clientForms();
	ruleBackups();
	console.log('LuCI runtime checks passed');
})().catch(err => { console.error(err); process.exitCode = 1; });
