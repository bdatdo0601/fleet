(() => {
  const state = {
    status: null,
    channels: [],
    emojis: [],
    manifestFormat: 'yaml',
    manifestText: '',
  };

  function showBanner(msg, isError) {
    const el = document.getElementById('banner');
    if (!msg) {
      el.className = 'banner hidden';
      el.textContent = '';
      return;
    }
    el.className = isError ? 'banner error' : 'banner';
    el.textContent = msg;
  }

  async function api(path, opts) {
    const res = await fetch(path, {
      headers: { 'Content-Type': 'application/json' },
      ...opts,
    });
    const text = await res.text();
    let data = {};
    try { data = text ? JSON.parse(text) : {}; } catch (_) {}
    if (!res.ok) {
      throw new Error(data.error || text || ('HTTP ' + res.status));
    }
    return data;
  }

  function clearEl(el) {
    while (el.firstChild) {
      el.removeChild(el.firstChild);
    }
  }

  function mk(tag, cls, text) {
    const el = document.createElement(tag);
    if (cls) el.className = cls;
    if (text !== undefined && text !== null) el.textContent = String(text);
    return el;
  }

  function csvToList(raw) {
    return String(raw || '')
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);
  }

  function renderListenerPill() {
    const pill = document.getElementById('listener-pill');
    const runtimes = (state.status && state.status.runtimes) || [];
    const main = runtimes.find((r) => r.role === 'listener');
    if (main && main.connected) {
      pill.className = 'pill pill-good';
      pill.textContent = 'Socket Mode Connected';
      return;
    }
    const errText = main && main.last_error ? ' (' + main.last_error + ')' : '';
    pill.className = 'pill pill-warn';
    pill.textContent = 'Disconnected' + errText;
  }

  function renderAccounts() {
    const wrap = document.getElementById('accounts-list');
    const select = document.getElementById('ch-account');
    clearEl(wrap);
    clearEl(select);

    const accounts = (state.status && state.status.accounts) || [];
    const runtimes = (state.status && state.status.runtimes) || [];

    if (accounts.length === 0) {
      wrap.appendChild(mk('div', 'hint', 'No Slack accounts detected. Run: fleet plugin setup slacker --profile <name>'));
      select.appendChild(mk('option', '', 'default'));
      return;
    }

    for (const a of accounts) {
      const opt = mk('option', '', a.id + (a.team_name ? ' (' + a.team_name + ')' : ''));
      opt.value = a.id;
      select.appendChild(opt);

      const rt = runtimes.find((r) => r.role === 'listener:' + a.id);
      const card = mk('div', 'card');
      const head = mk('div', 'card-head');
      head.appendChild(mk('strong', '', a.id));
      const badge = mk(
        'span',
        'pill ' + (rt && rt.connected ? 'pill-good' : (a.configured ? 'pill-warn' : 'pill-muted')),
        rt && rt.connected ? 'Connected' : (a.configured ? 'Idle' : 'Needs Setup')
      );
      head.appendChild(badge);
      card.appendChild(head);

      const details = [
        'Team: ' + (a.team_name || a.team_id || 'unknown'),
        'User: ' + (a.authorized_user || a.authorized_user_id || 'unset'),
        'Tokens: app=' + (a.has_app_token ? 'yes' : 'no') +
          ' user=' + (a.has_user_token ? 'yes' : 'no') +
          ' bot=' + (a.has_bot_token ? 'yes' : 'no') +
          ' sig=' + (a.has_signing_secret ? 'yes' : 'no'),
        'Enabled: ' + (a.enabled ? 'yes' : 'no') + ' | Unmapped send: ' + (a.allow_unmapped_send ? 'yes' : 'no'),
      ].join('\n');
      const meta = mk('div', 'card-meta');
      meta.style.whiteSpace = 'pre-line';
      meta.textContent = details;
      card.appendChild(meta);

      const actions = mk('div', 'card-actions');
      const verifyBtn = mk('button', 'btn btn-secondary btn-sm', 'Verify');
      verifyBtn.type = 'button';
      verifyBtn.onclick = async () => {
        try {
          await api('/api/accounts/' + encodeURIComponent(a.id) + '/verify', { method: 'POST' });
          showBanner('Verified account ' + a.id, false);
          await loadAll();
        } catch (err) {
          showBanner(err.message, true);
        }
      };
      const toggleBtn = mk('button', 'btn btn-secondary btn-sm', a.enabled ? 'Disable' : 'Enable');
      toggleBtn.type = 'button';
      toggleBtn.onclick = async () => {
        try {
          await api('/api/accounts/' + encodeURIComponent(a.id), {
            method: 'PATCH',
            body: JSON.stringify({ enabled: !a.enabled }),
          });
          await loadAll();
        } catch (err) {
          showBanner(err.message, true);
        }
      };
      const unmappedBtn = mk('button', 'btn btn-secondary btn-sm', a.allow_unmapped_send ? 'Block Unmapped Send' : 'Allow Unmapped Send');
      unmappedBtn.type = 'button';
      unmappedBtn.onclick = async () => {
        try {
          await api('/api/accounts/' + encodeURIComponent(a.id), {
            method: 'PATCH',
            body: JSON.stringify({ allow_unmapped_send: !a.allow_unmapped_send }),
          });
          await loadAll();
        } catch (err) {
          showBanner(err.message, true);
        }
      };
      actions.appendChild(verifyBtn);
      actions.appendChild(toggleBtn);
      actions.appendChild(unmappedBtn);
      card.appendChild(actions);
      wrap.appendChild(card);
    }
  }

  function renderChannels() {
    const tbody = document.getElementById('channels-tbody');
    clearEl(tbody);
    const teamByAccount = new Map();
    const accounts = (state.status && state.status.accounts) || [];
    for (const a of accounts) {
      if (a && a.id && a.team_id) {
        teamByAccount.set(a.id, a.team_id);
      }
    }
    for (const ch of state.channels) {
      const tr = mk('tr');
      tr.appendChild(mk('td', '', ch.account));
      const chTd = mk('td');
      const chLabel = (ch.channel_name ? '#' + ch.channel_name + ' ' : '') + '(' + ch.channel_id + ')';
      const teamID = teamByAccount.get(ch.account);
      const hasWebURL = Boolean(ch.channel_url && ch.channel_url.startsWith('https://'));
      if (teamID && ch.channel_id) {
        const appLink = mk('a', '', chLabel);
        appLink.href = 'slack://channel?team=' + encodeURIComponent(teamID) + '&id=' + encodeURIComponent(ch.channel_id);
        chTd.appendChild(appLink);
        if (hasWebURL) {
          chTd.appendChild(document.createTextNode(' '));
          const webLink = mk('a', '', '(web)');
          webLink.href = ch.channel_url;
          webLink.target = '_blank';
          webLink.rel = 'noopener noreferrer';
          chTd.appendChild(webLink);
        }
      } else if (hasWebURL) {
        const a = mk('a', '', chLabel);
        a.href = ch.channel_url;
        a.target = '_blank';
        a.rel = 'noopener noreferrer';
        chTd.appendChild(a);
      } else {
        chTd.textContent = chLabel;
      }
      tr.appendChild(chTd);
      const harnessParts = [];
      if (ch.harness) harnessParts.push('default=' + ch.harness);
      if (ch.reaction_emojis && ch.reaction_emojis.length) harnessParts.push('emojis=' + ch.reaction_emojis.join(','));
      tr.appendChild(mk('td', '', harnessParts.join(' | ') || 'global emoji map'));
      tr.appendChild(mk('td', '', (ch.devices || []).join(', ') + ' (' + (ch.strategy || 'first') + ', ' + (ch.policy || 'auto') + ')'));
      tr.appendChild(mk('td', '', ch.repo_path || '-'));
      const acl = [
        'read=' + (ch.allow_agent_read ? 'yes' : 'no'),
        'send=' + (ch.allow_agent_send ? 'yes' : 'no'),
        'devs=' + ((ch.allowed_devices && ch.allowed_devices.length) ? ch.allowed_devices.join(',') : 'all'),
      ].join(' ');
      tr.appendChild(mk('td', '', acl));

      const actTd = mk('td');
      const delBtn = mk('button', 'btn btn-danger btn-sm', 'Delete');
      delBtn.type = 'button';
      delBtn.onclick = async () => {
        try {
          await api('/api/mappings/channels?account=' + encodeURIComponent(ch.account) + '&channel_id=' + encodeURIComponent(ch.channel_id), {
            method: 'DELETE',
          });
          await loadAll();
        } catch (err) {
          showBanner(err.message, true);
        }
      };
      actTd.appendChild(delBtn);
      tr.appendChild(actTd);
      tbody.appendChild(tr);
    }
  }

  function renderEmojis() {
    const wrap = document.getElementById('emojis-list');
    clearEl(wrap);
    for (const em of state.emojis) {
      const chip = mk('div', 'chip');
      let label = ':' + em.emoji + ': -> ' + em.harness;
      if (em.backend) label += ' [' + em.backend + ']';
      chip.appendChild(mk('span', '', label));
      const del = mk('button', 'btn btn-danger btn-sm', 'x');
      del.type = 'button';
      del.onclick = async () => {
        try {
          await api('/api/mappings/emojis?emoji=' + encodeURIComponent(em.emoji), { method: 'DELETE' });
          await loadAll();
        } catch (err) {
          showBanner(err.message, true);
        }
      };
      chip.appendChild(del);
      wrap.appendChild(chip);
    }
  }

  async function loadManifest() {
    const res = await api('/api/manifest?format=' + encodeURIComponent(state.manifestFormat));
    state.manifestText = res.manifest || '';
    document.getElementById('manifest-code').textContent = state.manifestText;
  }

  async function loadAll() {
    try {
      const [st, mp] = await Promise.all([
        api('/api/status'),
        api('/api/mappings'),
      ]);
      state.status = st;
      state.channels = mp.channels || [];
      state.emojis = mp.emojis || [];
      renderListenerPill();
      renderAccounts();
      renderChannels();
      renderEmojis();
      await loadManifest();
    } catch (err) {
      showBanner(err.message, true);
    }
  }

  document.getElementById('refresh-btn').onclick = () => {
    showBanner('', false);
    loadAll();
  };

  document.getElementById('channel-form').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await api('/api/mappings/channels', {
        method: 'POST',
        body: JSON.stringify({
          account: document.getElementById('ch-account').value,
          channel: document.getElementById('ch-id').value,
          channel_name: document.getElementById('ch-name').value,
          enabled: true,
          devices: csvToList(document.getElementById('ch-devices').value),
          harness: document.getElementById('ch-harness').value,
          strategy: document.getElementById('ch-strategy').value,
          policy: document.getElementById('ch-policy').value,
          repo_path: document.getElementById('ch-repo').value,
          allowed_devices: csvToList(document.getElementById('ch-allowed-devices').value),
          reaction_emojis: csvToList(document.getElementById('ch-emojis').value),
          allow_agent_read: document.getElementById('ch-read').checked,
          allow_agent_send: document.getElementById('ch-send').checked,
        }),
      });
      showBanner('Saved channel mapping.', false);
      await loadAll();
    } catch (err) {
      showBanner(err.message, true);
    }
  };

  document.getElementById('emoji-form').onsubmit = async (e) => {
    e.preventDefault();
    try {
      await api('/api/mappings/emojis', {
        method: 'POST',
        body: JSON.stringify({
          emoji: document.getElementById('em-name').value,
          harness: document.getElementById('em-harness').value,
          backend: document.getElementById('em-backend').value,
          prompt_prefix: document.getElementById('em-prefix').value,
        }),
      });
      showBanner('Saved emoji mapping.', false);
      document.getElementById('em-name').value = '';
      await loadAll();
    } catch (err) {
      showBanner(err.message, true);
    }
  };

  document.getElementById('manifest-yaml-btn').onclick = () => {
    state.manifestFormat = 'yaml';
    loadManifest();
  };
  document.getElementById('manifest-json-btn').onclick = () => {
    state.manifestFormat = 'json';
    loadManifest();
  };
  document.getElementById('manifest-copy-btn').onclick = async () => {
    try {
      await navigator.clipboard.writeText(state.manifestText);
      showBanner('Manifest copied to clipboard.', false);
    } catch (err) {
      showBanner('Clipboard copy failed: ' + err.message, true);
    }
  };

  loadAll();
})();
