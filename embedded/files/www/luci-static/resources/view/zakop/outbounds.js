'use strict';
'require fs';
'require form';
'require ui';
'require uci';
'require view';
'require zakop.i18n as zakopI18n';
'require zakop.ui as zakopUI';
'require zakop.outboundcards as outboundCards';

var importPath = '/tmp/zakop-import.txt';
var _ = zakopI18n.translate;

function importWarning(res, label) {
	var warning = String(res.stderr || '').trim();
	if (!warning)
		return false;
	zakopUI.notify((label ? label + ' — ' : '') + _('Import warnings') + ' ' + warning, 'warning');
	return true;
}

function isReservedTag(tag) {
	return tag == 'direct' || tag == 'blocked' || tag == 'block' || tag == 'proxy_default';
}

function legacySettings(id) {
	var keys = [];
	function get(key) { return uci.get('zakop', id, key); }
	function enabled(key) { return /^(1|true|yes|on)$/i.test(get(key)); }
	if (get('import_error'))
		keys.push('import_error');
	if (enabled('insecure') || enabled('tls_insecure'))
		keys.push('insecure', 'tls_insecure');
	if (enabled('ech') || enabled('tls_ech'))
		keys.push('ech', 'tls_ech', 'ech_config', 'tls_ech_config', 'ech_config_path', 'tls_ech_config_path');
	if (Number(get('websocket_early_data')) || get('websocket_early_data_header'))
		keys.push('websocket_early_data', 'websocket_early_data_header');
	if (get('packet_encoding') && get('packet_encoding') != 'xudp')
		keys.push('packet_encoding');
	return keys;
}

function dependsTLS(option) {
	option.depends({ 'type': 'vless', 'tls': '1' });
	option.depends({ 'type': 'trojan', 'tls': '1' });
	option.depends('type', 'hysteria2');
}

function dependsReality(option) {
	option.depends({ 'type': 'vless', 'tls': '1', 'reality': '1' });
}

function dependsTransport(option, transport) {
	option.depends({ 'type': 'vless', 'transport': transport });
	option.depends({ 'type': 'trojan', 'transport': transport });
}

function addProxyOutboundChoices(option) {
	var first = '';

	uci.sections('zakop', 'outbound', function(section, sid) {
		var tag = String(section.tag || sid || section['.name'] || '').trim();
		var label = String(section.label || section.name || tag).trim();

		if (tag == '' || isReservedTag(tag))
			return;

		if (first == '' && zakopUI.outboundValidation(tag) === true)
			first = tag;
		option.value(tag, label || tag);
	});
	uci.sections('zakop', 'outbound_pool', function(section, sid) {
		var tag = String(section.tag || sid || section['.name'] || '').trim();
		var label = String(section.label || section.name || tag).trim();

		if (tag != '' && !isReservedTag(tag))
			option.value(tag, _('Pool: %s').format(label || tag));
	});

	option.validate = function(sid, value) { return zakopUI.outboundValidation(value); };
	zakopUI.disableUnsupportedChoices(option);
	option.default = first;
	option.rmempty = false;
}

function addUpdateIntervalChoices(option) {
	option.value('15', _('Every 15 minutes'));
	option.value('30', _('Every 30 minutes'));
	option.value('60', _('Every hour'));
	option.value('120', _('Every 2 hours'));
	option.value('180', _('Every 3 hours'));
	option.value('360', _('Every 6 hours'));
	option.value('720', _('Every 12 hours'));
	option.value('1440', _('Every day'));
}

function outboundTagExists(tag) {
	var found = false;

	tag = String(tag || '').trim();
	uci.sections('zakop', 'outbound', function(section, sid) {
		var existing = String(section.tag || sid || section['.name'] || '').trim();

		if (existing == tag)
			found = true;
	});
	uci.sections('zakop', 'outbound_pool', function(section, sid) {
		var existing = String(section.tag || sid || section['.name'] || '').trim();

		if (existing == tag)
			found = true;
	});

	return found;
}

function concreteOutboundTagExists(tag) {
	var found = false;

	tag = String(tag || '').trim();
	uci.sections('zakop', 'outbound', function(section, sid) {
		var existing = String(section.tag || sid || section['.name'] || '').trim();

		if (existing == tag && !isReservedTag(existing))
			found = true;
	});

	return found;
}

function outboundDisplayLabels() {
	var labels = {};

	uci.sections('zakop', 'outbound', function(section, sid) {
		var tag = String(section.tag || sid || section['.name'] || '').trim();
		var label = String(section.label || section.name || tag).trim();

		if (tag != '')
			labels[tag] = label || tag;
	});

	return labels;
}

function poolPriorityText(section_id) {
	var members = L.toArray(uci.get('zakop', section_id, 'outbound'));
	var labels = outboundDisplayLabels();
	var full = [];
	var content = [];

	if (!members.length)
		return '-';

	for (var i = 0; i < members.length; i++) {
		var label = labels[members[i]] || members[i];

		full.push(label);
		if (i > 0)
			content.push(E('span', { 'style': 'flex:0 0 auto' }, '→'));
		content.push(E('span', {
			'title': label,
			'style': 'display:block;flex:0 1 auto;min-width:5ch;max-width:100%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap'
		}, label));
	}

	return E('span', {
		'title': full.join(' → '),
		'style': 'display:flex;width:100%;min-width:0;max-width:100%;align-items:center;gap:.35em;overflow:hidden'
	}, content);
}

function outboundTag(section_id) {
	return String(uci.get('zakop', section_id, 'tag') || section_id || '').trim();
}

function addNamedSectionValidator(el, section, reservedMessage, checkOutboundTags) {
	var nameEl = el.querySelector('.cbi-section-create-name');

	ui.addValidator(nameEl, 'uciname', true, L.bind(function(value) {
		var button = el.querySelector('.cbi-section-create > .cbi-button-add');
		var config = this.uciconfig || this.map.config;
		var name = String(value || '').trim();

		if (name == '') {
			button.disabled = true;
			return true;
		}

		if (isReservedTag(name)) {
			button.disabled = true;
			return reservedMessage;
		}

		if (uci.get(config, name)) {
			button.disabled = true;
			return _('Expecting: %s').format(_('unique UCI identifier'));
		}

		if (checkOutboundTags && outboundTagExists(name)) {
			button.disabled = true;
			return _('Expecting: %s').format(_('unique outbound tag'));
		}

		button.disabled = null;
		return true;
	}, section), 'blur', 'keyup');
}

function normalizeOutbounds() {
	uci.sections('zakop', 'outbound', function(section, sid) {
		var tag = String(uci.get('zakop', sid, 'tag') || '').trim();
		var label = String(uci.get('zakop', sid, 'label') || uci.get('zakop', sid, 'name') || '').trim();

		if (sid == 'proxy_default' || tag == 'proxy_default')
			return;

		if (tag == '')
			uci.set('zakop', sid, 'tag', sid);

		if (label == '')
			uci.set('zakop', sid, 'label', sid);

		if (uci.get('zakop', sid, 'type') == null)
			uci.set('zakop', sid, 'type', 'vless');
	});
}

function normalizeSubscriptions() {
	uci.sections('zakop', 'subscription', function(section, sid) {
		uci.unset('zakop', sid, 'enabled');

		if (uci.get('zakop', sid, 'label') == null)
			uci.set('zakop', sid, 'label', sid);

		if (uci.get('zakop', sid, 'auto_update') == null)
			uci.set('zakop', sid, 'auto_update', '0');

		if (uci.get('zakop', sid, 'update_schedule') == null)
			uci.set('zakop', sid, 'update_schedule', 'time');

		if (uci.get('zakop', sid, 'update_hour') == null)
			uci.set('zakop', sid, 'update_hour', '0');

		if (uci.get('zakop', sid, 'update_interval_minutes') == null)
			uci.set('zakop', sid, 'update_interval_minutes', '360');

		if (uci.get('zakop', sid, 'update_via') == null)
			uci.set('zakop', sid, 'update_via', 'direct');
	});
}

function normalizeAll() {
	normalizeOutbounds();
	normalizeSubscriptions();
}

return view.extend({
	load: function() {
		return zakopUI.loadOutbounds().then(function() {
			zakopUI.syncRulesTab();
		});
	},

	handleSave: function() {
		return this.map.save(normalizeAll).then(function() {
			return ui.changes.init();
		});
	},

	handleSaveCommitConfig: function() {
		return this.handleSave().then(function() {
			return zakopUI.commitConfig();
		});
	},

	handleSaveApply: function(ev) {
		return this.handleSave(ev)
			.then(function() {
				return zakopUI.applyAndRestart();
			});
	},

	showImportModal: function() {
		var importButton, cancelButton;
		var textarea = E('textarea', {
			'class': 'cbi-input-textarea',
			'style': 'width:100%',
			'rows': 8,
			'placeholder': 'Xray JSON / vless://...\nhysteria2://...\nss://...\ntrojan://...'
		});
		var status = E('span', {
			'style': 'display:none;margin-left:1em'
		}, _('Importing...'));

		cancelButton = E('button', {
			'class': 'cbi-button cbi-button-neutral',
			'click': ui.hideModal
		}, _('Cancel'));
		importButton = E('button', {
			'class': 'cbi-button cbi-button-action',
			'click': L.bind(function(ev) {
				var value = String(textarea.value || '').trim();

				ev.preventDefault();
				if (value == '') {
					textarea.focus();
					return Promise.resolve();
				}

				importButton.disabled = true;
				cancelButton.disabled = true;
				textarea.disabled = true;
				importButton.textContent = _('Importing...');
				status.style.display = '';

				return this.handleManualImport(value).catch(function(err) {
					importButton.disabled = null;
					cancelButton.disabled = null;
					textarea.disabled = null;
					importButton.textContent = _('Import');
					status.style.display = 'none';
					zakopUI.notify(E('p', {}, [ err.message || err ]), 'danger');
				});
			}, this)
		}, _('Import'));

		ui.showModal(_('Import outbounds'), [
			E('div', { 'class': 'cbi-value' }, [
				E('label', { 'class': 'cbi-value-title' }, _('Links')),
				E('div', { 'class': 'cbi-value-field' }, textarea)
			]),
			E('div', { 'class': 'right' }, [
				cancelButton,
				' ',
				importButton,
				status
			])
		]);
	},

	handleManualImport: function(value) {
		value = String(value || '').trim();

		if (value == '')
			return Promise.resolve();

		return fs.write(importPath, value + '\n', 384)
			.then(function() {
				return zakopUI.runJob('import');
			})
			.then(function(res) {
				if (res.code)
					throw new Error(res.stderr || res.stdout || _('Import failed'));

				return zakopUI.restart().then(function() {
					if (!res.stderr)
						return window.location.reload();
					ui.showModal(_('Import outbounds'), [
						E('p', {}, [ _('Import warnings') ]),
						E('p', {}, [ res.stderr ]),
						E('div', { 'class': 'right' }, [
							E('button', { 'class': 'cbi-button', 'click': function() { window.location.reload(); } }, _('Close'))
						])
					]);
				});
			});
	},

	handleSubscriptionUpdate: function(section_id, modalMap) {
		if (this.subscriptionUpdating || this.subscriptionUpdateAllRunning)
			return Promise.resolve();
		this.subscriptionUpdating = section_id;
		this.setSubscriptionUpdateButtons();

		var self = this;
		var label = uci.get('zakop', section_id, 'label') || section_id;
		var prepared = modalMap ? modalMap.save(normalizeAll, true).then(function() {
			return self.map.load();
		}).then(function() {
			return self.map.reset();
		}).then(function() {
			ui.hideModal();
		}) : Promise.resolve();

		return prepared.then(function() {
			return self.handleSaveCommitConfig();
		}).then(function() {
			return zakopUI.runJob('subscriptions', [ section_id ]);
		}).then(function(res) {
			if (res.code)
				throw new Error(res.stderr || res.stdout || _('Update failed'));
			return self.refreshSubscriptions().then(function() { return res; });
		}).then(function(res) {
			if (!importWarning(res, label))
				zakopUI.notify(_('Subscription "%s" updated.').format(label), 'success');
		}).catch(function(err) {
			zakopUI.notify(String(err.message || err), 'danger');
		}).finally(function() {
			self.subscriptionUpdating = null;
			self.setSubscriptionUpdateButtons();
		});
	},

	handleSubscriptionUpdateAll: function() {
		if (this.subscriptionUpdating || this.subscriptionUpdateAllRunning)
			return Promise.resolve();
		var self = this;
		this.subscriptionUpdateAllRunning = true;
		this.setSubscriptionUpdateButtons();
		this.setSubscriptionUpdateAllButton(true);

		return this.handleSaveCommitConfig()
			.then(function() {
				var names = uci.sections('zakop', 'subscription').map(function(section) { return section['.name']; });
				if (names.length == 0)
					throw new Error(_('No subscriptions configured'));
				return self.runSubscriptionUpdates(names);
			})
			.then(function(result) {
				if (result.failures.length)
					self.showSubscriptionUpdateFailures(result.failures);
				return self.refreshSubscriptions().then(function() {
					if (!result.failures.length && !result.warned)
						zakopUI.notify(_('Subscriptions updated.'), 'success');
				});
			})
			.catch(function(err) {
				zakopUI.notify(String(err.message || err), 'danger');
			})
			.finally(function() {
				self.subscriptionUpdateAllRunning = false;
				self.setSubscriptionUpdateButtons();
				self.setSubscriptionUpdateAllButton(false);
			});
	},

	refreshSubscriptions: function() {
		var self = this;
		return zakopUI.restart().finally(function() {
			uci.unload('zakop');
			return zakopUI.loadOutbounds().then(function() {
				return self.map.load();
			}).then(function() { return self.map.reset(); });
		});
	},

	setSubscriptionUpdateButtons: function() {
		var updating = this.subscriptionUpdating;
		var busy = !!updating || this.subscriptionUpdateAllRunning;
		var buttons = document.querySelectorAll('button[data-zakop-subscription-update]');
		for (var i = 0; i < buttons.length; i++) {
			var active = buttons[i].getAttribute('data-zakop-subscription-update') == updating;
			buttons[i].disabled = !!busy;
			buttons[i].classList.toggle('spinning', active);
			buttons[i].textContent = active ? _('Updating…') : _('Update');
		}
		var all = document.querySelector('[data-zakop-subscriptions-update-all]');
		if (all)
			all.disabled = !!busy;
	},

	runSubscriptionUpdates: function(names) {
		var failures = [], warned = false;
		var self = this;
		var chain = Promise.resolve();

		names.forEach(function(name, index) {
			chain = chain.then(function() {
				self.setSubscriptionUpdateAllButton(true, index + 1, names.length);
				return zakopUI.runJob('subscriptions', [ name ])
					.then(function(res) {
						if (res.code)
							failures.push({ name: name, error: res.stderr || res.stdout || _('Update failed') });
						else if (importWarning(res, name))
							warned = true;
					}, function(err) {
						failures.push({ name: name, error: err.message || err });
					});
			});
		});

		return chain.then(function() { return { failures: failures, warned: warned }; });
	},

	setSubscriptionUpdateAllButton: function(running, current, total) {
		var buttons = document.querySelectorAll('[data-zakop-subscriptions-update-all]');
		var text = running && total ? _('Updating %d/%d…').format(current, total) : (running ? _('Updating all…') : _('Update all'));

		for (var i = 0; i < buttons.length; i++) {
			buttons[i].disabled = running || !!this.subscriptionUpdating;
			buttons[i].textContent = text;
		}
	},

	showSubscriptionUpdateFailures: function(failures) {
		zakopUI.notify(E('div', {}, [
			E('p', {}, _('Some subscriptions failed to update. Successful updates were kept.')),
			E('ul', {}, failures.map(function(item) {
				return E('li', {}, [ E('strong', {}, item.name + ': '), String(item.error || _('Update failed')) ]);
			}))
		]), 'warning');
	},

	handleOutboundLatencyTest: function() {
		var targets;

		this.latencyTesting = true;
		this.setOutboundLatencyButton(true);
		this.setOutboundLatencyRowButtons(true);

		return this.handleSaveCommitConfig()
			.then(L.bind(function() {
				targets = [];
				uci.sections('zakop', 'outbound', function(section, sid) {
					var tag = String(section.tag || section['.name'] || sid || '').trim();
					if (tag == '' || isReservedTag(tag))
						return;
					targets.push({
						tag: tag,
						label: String(section.label || section.name || tag),
						server: String(section.server || section.address || '') + (section.port ? ':' + section.port : '')
					});
				});
				if (targets.length == 0)
					throw new Error(_('No custom outbounds configured'));

				// map.save() redraws the GridSection. Start progress only after
				// the new table nodes have replaced the old ones.
				this.setOutboundLatencyStatus(_('Not tested'), '', '');
				return this.runOutboundLatencyTests(targets);
			}, this))
			.then(L.bind(function(report) {
				this.updateOutboundLatencyResults(report);
				zakopUI.notify(E('p', {}, _('Latency test completed.')), 'info');
			}, this));
	},

	handleSingleOutboundLatencyTest: function(section_id) {
		var target;

		this.latencyTesting = true;
		this.setOutboundLatencyButton(true);
		this.setOutboundLatencyRowButtons(true, outboundTag(section_id));

		return this.handleSaveCommitConfig()
			.then(L.bind(function() {
				target = this.outboundLatencyTarget(section_id);
				if (!target)
					throw new Error(_('Outbound not found'));

				// map.save() redraws the GridSection, so update the newly
				// rendered row before starting the test.
				this.setOutboundLatencyStatus(_('Testing…'), 'spinning', '', target.tag);
				this.setOutboundLatencyRowButtons(true, target.tag);
				return this.runOutboundLatencyTests([ target ], true);
			}, this))
			.then(L.bind(function(report) {
				this.updateOutboundLatencyResults(report, true);
				zakopUI.notify(E('p', {}, _('Latency test completed.')), 'info');
			}, this));
	},

	outboundLatencyTarget: function(section_id) {
		var tag = outboundTag(section_id);

		if (tag == '' || isReservedTag(tag) || uci.get('zakop', section_id) == null)
			return null;

		return {
			tag: tag,
			label: String(uci.get('zakop', section_id, 'label') || uci.get('zakop', section_id, 'name') || tag),
			server: String(uci.get('zakop', section_id, 'server') || uci.get('zakop', section_id, 'address') || '') +
				(uci.get('zakop', section_id, 'port') ? ':' + uci.get('zakop', section_id, 'port') : '')
		};
	},

	runOutboundLatencyTests: function(targets, preserveMissing) {
		var self = this;
		var report = { target: '', results: [] };
		var args = targets.length == 1 ? [ targets[0].tag ] : [];
		function progress(stdout) {
			// Ignore an incomplete final line while the worker is writing it.
			var lines = String(stdout || '').split('\n');
			for (var i = lines.length - 2; i >= 0; i--) {
				if (!lines[i].trim()) continue;
				var next = JSON.parse(lines[i]);
				if (!Array.isArray(next.results))
					throw new Error(_('Invalid latency test response'));
				report = next;
				self.setOutboundLatencyButton(true, report.results.length, targets.length);
				self.updateOutboundLatencyResults(report, true);
				return;
			}
		}
		targets.forEach(function(target) {
			self.setOutboundLatencyStatus(_('Testing…'), 'spinning', '', target.tag);
		});
		return zakopUI.runJob('latency', args, progress).then(function(res) {
			if (res.code)
				throw new Error(res.stderr || _('Latency test failed'));
			if (report.results.length != targets.length)
				throw new Error(_('Invalid latency test response'));
			return report;
		});
	},

	outboundLatencyFailure: function(target, error) {
		return {
			tag: target.tag,
			label: target.label,
			server: target.server,
			ok: false,
			error: String(error || _('Latency test failed'))
		};
	},

	setOutboundLatencyButton: function(testing, current, total) {
		var buttons = document.querySelectorAll('[data-zakop-latency-button]');
		var text = testing && total ? _('Testing %d/%d…').format(current, total) : (testing ? _('Testing…') : _('Test latency'));

		for (var i = 0; i < buttons.length; i++) {
			buttons[i].disabled = testing ? true : null;
			buttons[i].textContent = text;
		}
	},

	setOutboundLatencyRowButtons: function(testing, activeTag) {
		var buttons = document.querySelectorAll('[data-zakop-latency-row-button]');

		for (var i = 0; i < buttons.length; i++) {
			var active = activeTag && buttons[i].getAttribute('data-zakop-latency-row-button') == activeTag;

			buttons[i].disabled = testing || zakopUI.outboundValidation(buttons[i].getAttribute('data-zakop-latency-row-button')) !== true ? true : null;
			buttons[i].textContent = testing && active ? _('Testing…') : _('Test');
		}
	},

	setOutboundLatencyStatus: function(text, className, title, tag) {
		var cells = document.querySelectorAll('[data-zakop-latency-tag]');

		for (var i = 0; i < cells.length; i++) {
			if (tag && cells[i].getAttribute('data-zakop-latency-tag') != tag)
				continue;
			cells[i].textContent = text;
			cells[i].className = className || '';
			cells[i].title = title || '';
		}
	},

	setOutboundLatencyInterrupted: function(err) {
		var cells = document.querySelectorAll('[data-zakop-latency-tag]');
		for (var i = 0; i < cells.length; i++) {
			// Keep successful and failed proxy measurements already received.
			if (!cells[i].classList.contains('spinning'))
				continue;
			cells[i].textContent = _('Test interrupted');
			cells[i].className = 'label warning';
			cells[i].title = err.message || String(err);
		}
	},

	updateOutboundLatencyResults: function(report, preserveMissing, root) {
		var results = Array.isArray(report && report.results) ? report.results : [];
		var byTag = preserveMissing && this.outboundLatencyResults || Object.create(null);
		var best = null;
		var cells = (root || document).querySelectorAll('[data-zakop-latency-tag]');

		for (var i = 0; i < results.length; i++) {
			var result = results[i] || {};
			var tag = String(result.tag || '');

			if (tag == '')
				continue;
			byTag[tag] = result;
		}
		this.outboundLatencyResults = byTag;
		this.outboundLatencyTargetURL = report && report.target || this.outboundLatencyTargetURL || '';
		Object.keys(byTag).forEach(function(tag) {
			var item = byTag[tag];
			if (item.ok && Number(item.latency_ms) > 0 && (best == null || Number(item.latency_ms) < best))
				best = Number(item.latency_ms);
		});

		for (var j = 0; j < cells.length; j++) {
			var cell = cells[j];
			var cellResult = byTag[cell.getAttribute('data-zakop-latency-tag')];

			if (!cellResult && preserveMissing) {
				continue;
			} else if (!cellResult) {
				cell.textContent = _('Not tested');
				cell.className = '';
				cell.title = '';
			} else if (cellResult.ok && Number(cellResult.latency_ms) > 0) {
				cell.textContent = String(cellResult.latency_ms) + ' ms';
				cell.className = Number(cellResult.latency_ms) == best ? 'label success' : 'label';
				cell.title = this.outboundLatencyTargetURL;
			} else {
				cell.textContent = _('Failed');
				cell.className = 'label danger';
				cell.title = cellResult.error || _('Latency test failed');
			}
		}
		if (!root && this.sortOutboundCards)
			this.sortOutboundCards();
	},

	render: function() {
		var m, s, o, self, pool, sub;

		zakopUI.syncRulesTab();

		m = new form.Map('zakop', _('zakop'));
		this.map = m;
		self = this;

		s = m.section(form.GridSection, 'outbound', _('Outbounds'));
		s.anonymous = false;
		s.addremove = true;
		s.modaltitle = _('Outbound details');
		s.addModalOptions = function(section, id) {
			var type = uci.get('zakop', id, 'type');
			if (type != 'balancer' && type != 'xray')
				return;
			section.children = section.children.filter(function(field) { return field.option == 'label'; });
			var json = section.option(form.TextValue, 'xray_profile', _('Xray profile (JSON)'),
				_('Contains server credentials. Only the proxy and balancer settings are imported.'));
			json.rows = 18;
			json.rmempty = false;
			json.cfgvalue = function(sid) {
				var raw = uci.get('zakop', sid, 'xray_profile');
				try { return JSON.stringify(JSON.parse(raw), null, 2); }
				catch (e) { return raw; }
			};
			json.validate = function(sid, value) {
				try {
					var obj = JSON.parse(value);
					if (obj && typeof obj == 'object' && !Array.isArray(obj)) return true;
				} catch (e) {}
				return _('Expected a JSON object');
			};
			json.write = function(sid, value) {
				uci.set('zakop', sid, 'xray_profile', JSON.stringify(JSON.parse(value)));
			};
		};
		s.renderContents = function() {
			var node = form.GridSection.prototype.renderContents.apply(this, arguments);
			self.updateOutboundLatencyResults({ results: [] }, true, node);
			return outboundCards.render(node, self);
		};
		s.sectiontitle = function(section_id) {
			return uci.get('zakop', section_id, 'label') || uci.get('zakop', section_id, 'name') || section_id;
		};
		s.filter = function(section_id) {
			var tag = String(uci.get('zakop', section_id, 'tag') || section_id || '').trim();
			return tag != 'proxy_default';
		};
		s.renderRowActions = function(section_id) {
			var actionsCell = form.GridSection.prototype.renderRowActions.apply(this, arguments);
			var actions = actionsCell.lastElementChild;
			var tag = outboundTag(section_id);
			var testButton = E('button', {
				'type': 'button',
				'title': _('Test latency'),
				'class': 'btn cbi-button cbi-button-neutral',
				'data-zakop-latency-row-button': tag,
				'disabled': self.latencyTesting || zakopUI.outboundValidation(tag) !== true ? true : null,
				'click': function(ev) {
					ev.preventDefault();
					ev.stopPropagation();

					return self.handleSingleOutboundLatencyTest(section_id).then(function() {
						self.latencyTesting = false;
						self.setOutboundLatencyButton(false);
						self.setOutboundLatencyRowButtons(false);
					}, function(err) {
						self.latencyTesting = false;
						self.setOutboundLatencyButton(false);
						self.setOutboundLatencyRowButtons(false);
						self.setOutboundLatencyStatus(_('Test interrupted'), 'label warning', err.message || err, tag);
						zakopUI.notify(E('p', {}, [ err.message || err ]), 'danger');
					});
				}
			}, self.latencyTesting ? _('Testing…') : _('Test'));

			actions.insertBefore(testButton, actions.firstChild);
			return actionsCell;
		};
		s.renderSectionAdd = function() {
			var el = form.GridSection.prototype.renderSectionAdd.apply(this, arguments);
			var latencyButton;
			addNamedSectionValidator(el, this, _('This tag is reserved'), true);
			el.appendChild(E('button', {
				'class': 'cbi-button cbi-button-action',
				'click': function(ev) {
					ev.preventDefault();
					return self.showImportModal();
				}
			}, _('Import')));
			latencyButton = E('button', {
				'class': 'cbi-button cbi-button-action',
				'style': 'margin-left:.5em',
				'data-zakop-latency-button': '1',
				'disabled': self.latencyTesting ? true : null,
				'click': function(ev) {
					ev.preventDefault();
					return self.handleOutboundLatencyTest().then(function() {
						self.latencyTesting = false;
						self.setOutboundLatencyButton(false);
						self.setOutboundLatencyRowButtons(false);
					}, function(err) {
						self.latencyTesting = false;
						self.setOutboundLatencyButton(false);
						self.setOutboundLatencyRowButtons(false);
						self.setOutboundLatencyInterrupted(err);
						zakopUI.notify(E('p', {}, [ err.message || err ]), 'danger');
					});
				}
			}, self.latencyTesting ? _('Testing…') : _('Test latency'));
			el.appendChild(latencyButton);

			return el;
		};

		o = s.option(form.Value, 'label', _('Name'));
		o.cfgvalue = function(section_id) {
			return uci.get('zakop', section_id, 'label') || uci.get('zakop', section_id, 'name') || section_id;
		};
		o.write = function(section_id, formvalue) {
			var label = String(formvalue || '').trim();
			uci.set('zakop', section_id, 'label', label || section_id);
		};
		o.validate = function(section_id, value) {
			var label = String(value || section_id || '').trim();

			if (label == '')
				return _('Name is required');

			return true;
		};
		o.rmempty = false;
		o.modalonly = true;

		o = s.option(form.ListValue, 'type', _('Type'));
		o.value('vless', _('VLESS'));
		o.value('hysteria2', _('Hysteria2'));
		o.value('shadowsocks', _('Shadowsocks'));
		o.value('trojan', _('Trojan'));
		o.textvalue = function(id) {
			var type = uci.get('zakop', id, 'type');
			if (type == 'balancer') return _('Balancer');
			if (type == 'xray') return 'Xray JSON';
			return form.ListValue.prototype.textvalue.call(this, id);
		};
		o.default = 'vless';
		o.rmempty = false;

		o = s.option(form.Value, 'server', _('Address'));
		o.cfgvalue = function(section_id) {
			return uci.get('zakop', section_id, 'server') || uci.get('zakop', section_id, 'address');
		};
		o.write = function(section_id, formvalue) {
			uci.set('zakop', section_id, 'server', String(formvalue || '').trim());
		};
		o.datatype = 'host';
		o.rmempty = false;

		o = s.option(form.Value, 'port', _('Port'));
		o.datatype = 'port';
		o.rmempty = false;

		o = s.option(form.DummyValue, '_latency', _('URLTest delay'));
		o.modalonly = false;
		o.textvalue = function(section_id) {
			return E('span', {
				'data-zakop-latency-tag': outboundTag(section_id),
				'style': 'font-size:1.1em;font-weight:600;white-space:nowrap'
			}, _('Not tested'));
		};

		o = s.option(form.Value, 'uuid', _('UUID'));
		o.depends('type', 'vless');
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.ListValue, 'flow', _('Flow'));
		o.value('', _('None'));
		o.value('xtls-rprx-vision');
		o.depends('type', 'vless');
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.ListValue, 'hysteria_obfs_type', _('Obfuscate type'));
		o.value('', _('Disable'));
		o.value('salamander', _('Salamander'));
		o.depends('type', 'hysteria2');
		o.modalonly = true;

		o = s.option(form.Value, 'hysteria_obfs_password', _('Obfuscate password'));
		o.password = true;
		o.depends({ 'type': 'hysteria2', 'hysteria_obfs_type': /[\s\S]/ });
		o.modalonly = true;

		o = s.option(form.Value, 'hysteria_down_mbps', _('Max download speed'));
		o.datatype = 'uinteger';
		o.depends('type', 'hysteria2');
		o.modalonly = true;

		o = s.option(form.Value, 'hysteria_up_mbps', _('Max upload speed'));
		o.datatype = 'uinteger';
		o.depends('type', 'hysteria2');
		o.modalonly = true;

		o = s.option(form.Flag, '_clear_legacy', _('Remove incompatible settings on save'),
			_('Clears import errors and incompatible legacy settings. Check the protocol and all fields first.'));
		o.modalonly = true;
		o.default = '0';
		o.render = function(index, id, inTable) {
			if (!legacySettings(id).length)
				return E('span', { 'hidden': true });
			return form.Flag.prototype.render.call(this, index, id, inTable);
		};
		o.write = function(id, value) {
			if (value == '1')
				legacySettings(id).forEach(function(key) { uci.unset('zakop', id, key); });
		};
		o.remove = function() {};

		o = s.option(form.Flag, 'tls', _('TLS'));
		o.enabled = '1';
		o.disabled = '0';
		o.depends('type', 'vless');
		o.depends('type', 'trojan');
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.Value, 'server_name', _('TLS SNI'));
		dependsTLS(o);
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.DynamicList, 'alpn', _('TLS ALPN'));
		dependsTLS(o);
		o.placeholder = 'h2';
		o.rmempty = true;
		o.modalonly = true;


		o = s.option(form.ListValue, 'tls_min_version', _('Minimum TLS version'));
		o.value('', _('Default'));
		o.value('1.0');
		o.value('1.1');
		o.value('1.2');
		o.value('1.3');
		dependsTLS(o);
		o.modalonly = true;

		o = s.option(form.ListValue, 'tls_max_version', _('Maximum TLS version'));
		o.value('', _('Default'));
		o.value('1.0');
		o.value('1.1');
		o.value('1.2');
		o.value('1.3');
		dependsTLS(o);
		o.modalonly = true;

		o = s.option(form.DynamicList, 'tls_cipher_suites', _('Cipher suites'));
		o.placeholder = 'TLS_AES_128_GCM_SHA256';
		dependsTLS(o);
		o.modalonly = true;


		o = s.option(form.ListValue, 'utls_fingerprint', _('uTLS fingerprint'));
		o.value('', _('Disable'));
		o.value('360');
		o.value('android');
		o.value('chrome');
		o.value('edge');
		o.value('firefox');
		o.value('ios');
		o.value('qq');
		o.value('random');
		o.value('randomized');
		o.value('safari');
		dependsTLS(o);
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.Flag, 'reality', _('REALITY'));
		o.enabled = '1';
		o.disabled = '0';
		o.depends({ 'type': 'vless', 'tls': '1' });
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.Value, 'reality_public_key', _('REALITY public key'));
		o.password = true;
		dependsReality(o);
		o.rmempty = false;
		o.modalonly = true;

		o = s.option(form.Value, 'reality_short_id', _('REALITY short ID'));
		o.password = true;
		dependsReality(o);
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.ListValue, 'transport', _('Transport'));
		o.value('', _('None'));
		o.value('grpc', _('gRPC'));
		o.value('httpupgrade', _('HTTPUpgrade'));
		o.value('tcp', 'TCP');
		o.value('xhttp', 'XHTTP');
		o.value('ws', _('WebSocket'));
		o.depends('type', 'vless');
		o.depends('type', 'trojan');
		o.rmempty = true;
		o.modalonly = true;

		var transportOption = o;
		o = s.option(form.Value, 'xray_mode', _('XHTTP or gRPC mode'));
		dependsTransport(o, 'xhttp');
		dependsTransport(o, 'grpc');
		o.modalonly = true;
		o.validate = function(id, value) {
			var transport = transportOption.formvalue(id);
			var modes = transport == 'grpc' ? [ 'gun', 'multi' ] : [ 'auto', 'packet-up', 'stream-up', 'stream-one' ];
			return !value || modes.indexOf(value) >= 0 || modes.join(', ');
		};

		[
			[ 'grpc_authority', 'gRPC authority', 'grpc' ],
			[ 'xhttp_host', 'XHTTP Host', 'xhttp' ],
			[ 'xhttp_path', 'XHTTP path', 'xhttp' ],
			[ 'xhttp_extra', 'XHTTP extra (JSON)', 'xhttp' ],
			[ 'xray_finalmask', 'FinalMask (JSON)' ]
		].forEach(function(field) {
			var opt = s.option(form.Value, field[0], field[1]);
			opt.modalonly = true;
			if (field[2])
				dependsTransport(opt, field[2]);
			if (field[0] == 'xhttp_extra' || field[0] == 'xray_finalmask')
				opt.validate = function(id, value) {
					if (!value) return true;
					try {
						var obj = JSON.parse(value);
						if (obj && typeof obj == 'object' && !Array.isArray(obj)) return true;
					} catch (e) {}
					return _('Invalid JSON object');
				};
		});

		o = s.option(form.Value, 'grpc_service_name', _('gRPC service name'));
		dependsTransport(o, 'grpc');
		o.modalonly = true;

		o = s.option(form.Value, 'httpupgrade_host', _('Host'));
		o.datatype = 'hostname';
		dependsTransport(o, 'httpupgrade');
		o.modalonly = true;

		o = s.option(form.Value, 'http_path', _('Path'));
		dependsTransport(o, 'httpupgrade');
		o.modalonly = true;

		o = s.option(form.Value, 'ws_host', _('Host'));
		dependsTransport(o, 'ws');
		o.modalonly = true;

		o = s.option(form.Value, 'ws_path', _('Path'));
		dependsTransport(o, 'ws');
		o.modalonly = true;


		o = s.option(form.ListValue, 'packet_encoding', _('Packet encoding'));
		o.value('', _('none'));
		// Leave an unsupported stored value untouched until explicitly reset.
		o.cfgvalue = function(id) {
			return uci.get('zakop', id, 'packet_encoding') == 'xudp' ? 'xudp' : '';
		};
		o.remove = function(id) {
			if (uci.get('zakop', id, 'packet_encoding') == 'xudp')
				uci.unset('zakop', id, 'packet_encoding');
		};
		o.value('xudp', _('XUDP'));
		o.depends('type', 'vless');
		o.modalonly = true;

		o = s.option(form.Value, 'password', _('Password'));
		o.password = true;
		o.depends('type', 'hysteria2');
		o.depends('type', 'shadowsocks');
		o.depends('type', 'trojan');
		o.rmempty = true;
		o.modalonly = true;

		o = s.option(form.ListValue, 'method', _('Encrypt method'));
		o.value('2022-blake3-aes-128-gcm');
		o.value('2022-blake3-aes-256-gcm');
		o.value('2022-blake3-chacha20-poly1305');
		o.value('aes-128-gcm');
		o.value('aes-256-gcm');
		o.value('chacha20-ietf-poly1305');
		o.value('xchacha20-ietf-poly1305');
		// A legacy method must never be replaced by the first cipher on save.
		o.value('', _('Choose a supported method'));
		o.cfgvalue = function(id) {
			var method = String(uci.get('zakop', id, 'method') || uci.get('zakop', id, 'shadowsocks_encrypt_method') || '').toLowerCase();
			var aliases = {
				aead_aes_128_gcm: 'aes-128-gcm', aead_aes_256_gcm: 'aes-256-gcm',
				aead_chacha20_poly1305: 'chacha20-ietf-poly1305', 'chacha20-poly1305': 'chacha20-ietf-poly1305',
				aead_xchacha20_poly1305: 'xchacha20-ietf-poly1305', 'xchacha20-poly1305': 'xchacha20-ietf-poly1305'
			};
			if (Object.prototype.hasOwnProperty.call(aliases, method))
				method = aliases[method];
			return this.keylist.indexOf(method) >= 0 ? method : '';
		};
		o.depends('type', 'shadowsocks');
		o.default = '';
		o.rmempty = false;
		o.modalonly = true;

		pool = m.section(form.GridSection, 'outbound_pool', _('Outbound pools'),
			_('A pool checks members in the displayed order, uses the first reachable outbound, and automatically returns to a higher-priority member after it recovers.'));
		pool.anonymous = false;
		pool.addremove = true;
		pool.nodescriptions = true;
		pool.modaltitle = _('Outbound pool details');
		pool.sectiontitle = function(section_id) {
			return uci.get('zakop', section_id, 'label') || uci.get('zakop', section_id, 'name') || section_id;
		};
		pool.renderSectionAdd = function() {
			var el = form.GridSection.prototype.renderSectionAdd.apply(this, arguments);
			addNamedSectionValidator(el, this, _('This tag is reserved'), true);
			return el;
		};

		o = pool.option(form.Value, 'label', _('Name'));
		o.cfgvalue = function(section_id) {
			return uci.get('zakop', section_id, 'label') || uci.get('zakop', section_id, 'name') || section_id;
		};
		o.write = function(section_id, formvalue) {
			var label = String(formvalue || '').trim();
			uci.set('zakop', section_id, 'label', label || section_id);
		};
		o.validate = function(section_id, value) {
			return String(value || section_id || '').trim() != '' ? true : _('Name is required');
		};
		o.rmempty = false;
		o.modalonly = true;

		o = pool.option(form.DynamicList, 'outbound', _('Priority order'),
			_('The top outbound has the highest priority. The next one is used only when every outbound above it is unavailable.'));
		uci.sections('zakop', 'outbound', function(section, sid) {
			var tag = String(section.tag || sid || section['.name'] || '').trim();
			var label = String(section.label || section.name || tag).trim();

			if (tag != '' && !isReservedTag(tag))
				o.value(tag, label || tag);
		});
		zakopUI.disableUnsupportedChoices(o);
		o.textvalue = function(section_id) {
			return poolPriorityText(section_id);
		};
		o.width = '55%';
		o.validate = function(_section_id, value) {
			var members = L.toArray(value).map(function(member) {
				return String(member || '').trim();
			}).filter(function(member) {
				return member != '';
			});
			for (var i = 0; i < members.length; i++) {
				if (zakopUI.outboundValidation(members[i]) !== true)
					return zakopUI.outboundValidation(members[i]);
				if (!concreteOutboundTagExists(members[i]))
					return _('Unknown outbound: %s').format(members[i]);
			}
			return true;
		};
		o.rmempty = false;

		o = pool.option(form.Value, 'check_url', _('Health check URL'));
		o.datatype = 'url';
		o.default = 'https://www.gstatic.com/generate_204';
		o.rmempty = false;
		o.modalonly = true;

		o = pool.option(form.Value, 'check_interval', _('Check interval (seconds)'));
		o.datatype = 'range(5,86400)';
		o.default = '60';
		o.rmempty = false;
		o.modalonly = true;

		sub = m.section(form.GridSection, 'subscription', _('Subscriptions'));
		sub.anonymous = false;
		sub.addremove = true;
		sub.modaltitle = _('Subscription details');
		sub.sectiontitle = function(section_id) {
			return uci.get('zakop', section_id, 'label') || uci.get('zakop', section_id, 'name') || section_id;
		};
		sub.renderRowActions = function(section_id) {
			var actionsCell = form.GridSection.prototype.renderRowActions.apply(this, arguments);
			var actions = actionsCell.lastElementChild;
			var updating = self.subscriptionUpdating == section_id;
			actions.insertBefore(E('button', {
				'class': 'cbi-button cbi-button-action' + (updating ? ' spinning' : ''),
				'data-zakop-subscription-update': section_id,
				'disabled': self.subscriptionUpdating || self.subscriptionUpdateAllRunning ? true : null,
				'click': function(ev) {
					ev.preventDefault();
					return self.handleSubscriptionUpdate(section_id);
				}
			}, updating ? _('Updating…') : _('Update')), actions.firstChild);
			return actionsCell;
		};
		sub.renderSectionAdd = function() {
			var el = form.GridSection.prototype.renderSectionAdd.apply(this, arguments);
			addNamedSectionValidator(el, this, _('This name is reserved'));
			el.appendChild(E('button', {
				'class': 'cbi-button cbi-button-action',
				'style': 'margin-left:.5em',
				'data-zakop-subscriptions-update-all': '1',
				'disabled': self.subscriptionUpdating || self.subscriptionUpdateAllRunning ? true : null,
				'click': function(ev) {
					ev.preventDefault();
					return self.handleSubscriptionUpdateAll();
				}
			}, self.subscriptionUpdateAllRunning ? _('Updating all…') : _('Update all')));
			return el;
		};

		o = sub.option(form.Value, 'label', _('Name'));
		o.cfgvalue = function(section_id) {
			return uci.get('zakop', section_id, 'label') || uci.get('zakop', section_id, 'name') || section_id;
		};
		o.write = function(section_id, formvalue) {
			var label = String(formvalue || '').trim();
			uci.set('zakop', section_id, 'label', label || section_id);
		};
		o.rmempty = false;
		o.modalonly = true;

		o = sub.option(form.Value, 'url', _('URL'));
		o.datatype = 'url';
		o.rmempty = false;

		o = sub.option(form.Flag, 'auto_update', _('Auto update'));
		o.enabled = '1';
		o.disabled = '0';
		o.default = '0';
		o.rmempty = false;
		o.editable = true;

		o = sub.option(form.ListValue, 'update_schedule', _('Schedule'));
		o.value('time', _('Fixed time'));
		o.value('interval', _('Interval'));
		o.default = 'time';
		o.depends('auto_update', '1');
		o.rmempty = false;
		o.modalonly = true;

		o = sub.option(form.ListValue, 'update_hour', _('Update hour'));
		for (var hour = 0; hour < 24; hour++)
			o.value(String(hour), String(hour).padStart(2, '0'));
		o.default = '0';
		o.depends({ 'auto_update': '1', 'update_schedule': 'time' });
		o.rmempty = false;
		o.modalonly = true;

		o = sub.option(form.ListValue, 'update_minute', _('Update minute'));
		for (var minute = 0; minute < 60; minute++)
			o.value(String(minute), String(minute).padStart(2, '0'));
		o.default = '0';
		o.depends({ 'auto_update': '1', 'update_schedule': 'time' });
		o.rmempty = false;
		o.modalonly = true;

		o = sub.option(form.ListValue, 'update_interval_minutes', _('Update interval'));
		addUpdateIntervalChoices(o);
		o.default = '360';
		o.depends({ 'auto_update': '1', 'update_schedule': 'interval' });
		o.rmempty = false;
		o.modalonly = true;

		o = sub.option(form.ListValue, 'update_via', _('Update via'));
		o.value('direct', 'direct');
		o.value('proxy', 'proxy');
		o.default = 'direct';
		o.rmempty = false;
		o.editable = true;

		o = sub.option(form.ListValue, 'update_outbound', _('Update outbound'));
		addProxyOutboundChoices(o);
		o.depends('update_via', 'proxy');
		o.modalonly = true;

		o = sub.option(form.DummyValue, 'node_count', _('Nodes'));
		o.cfgvalue = function(section_id) {
			return uci.get('zakop', section_id, 'node_count') || '-';
		};

		o = sub.option(form.DummyValue, 'last_update', _('Updated'));
		o.cfgvalue = function(section_id) {
			var value = uci.get('zakop', section_id, 'last_update');
			var timestamp = Number(value);

			if (!timestamp)
				return '-';

			return new Date(timestamp * 1000).toLocaleString();
		};

		o = sub.option(form.Button, '_update', _('Update'));
		o.inputstyle = 'action';
		o.inputtitle = _('Update');
		o.cfgvalue = function() {
			return true;
		};
		o.modalonly = true;
		o.onclick = function(ev, section_id) {
			return self.handleSubscriptionUpdate(section_id, this.map);
		};

		return m.render();
	}
});
