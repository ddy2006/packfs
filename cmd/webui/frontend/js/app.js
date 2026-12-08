// packfs WebUI — metadata console and serial workflow jobs.
// Data-plane job steps run through the WebUI job API (packfs CLI); direct
// metadata writes below remain imports, checks, and lifecycle updates.
(function () {
  'use strict';

  const $ = (sel, root) => (root || document).querySelector(sel);
  const $$ = (sel, root) => [...(root || document).querySelectorAll(sel)];

  const pages = ['dashboard', 'datasets', 'arcsets', 'shards', 'filesystem'];
  const state = {
    page: 'dashboard',
    online: false,
    health: null,
    datasets: [],
    arcsets: [],
    pgAvailable: false,
    coreError: '',
    arcsetError: '',
  };

  // ── formatting ──────────────────────────────────────────────────────────
  function esc(value) {
    return String(value == null ? '' : value)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }
  function fmtInt(v) {
    const n = Number(v || 0);
    return Number.isFinite(n) ? n.toLocaleString() : '0';
  }
  function fmtBytes(v) {
    let n = Number(v || 0);
    if (!Number.isFinite(n) || n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    let i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return `${n.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
  }
  function shortId(v) {
    const s = String(v || '');
    return s.length > 10 ? s.slice(0, 8) + '…' : (s || '-');
  }
  function fmtTime(v) {
    if (!v) return '-';
    const d = new Date(v);
    if (Number.isNaN(d.getTime())) return String(v);
    return d.toLocaleString();
  }
  function safe(value, fallback) { return value == null || value === '' ? (fallback || '-') : value; }

  const statusColors = {
    building: 'orange', built: 'green',
    defined: 'blue', completed: 'green',
    ok: 'green', degraded: 'orange', failed: 'red',
    planned: 'default', packing: 'orange', packed: 'green',
    open: 'blue', full: 'cyan', ec_ready: 'green', stale: 'red',
    none: 'default', ready: 'green',
    running: 'blue', succeeded: 'green', canceled: 'default',
    pending: 'default', skipped: 'default',
    DATA: 'blue', EC: 'purple', PAD: 'default',
    online: 'green', offline: 'default', staging: 'orange',
    global: 'blue', node: 'purple', object: 'cyan',
  };
  function tag(text, color) {
    const c = ['blue', 'green', 'red', 'orange', 'purple', 'cyan', 'default'].includes(color) ? color : 'default';
    return `<span class="tag tag-${c}">${esc(text || '-')}</span>`;
  }
  function statusTag(value) { return tag(value || '-', statusColors[value]); }
  function booleanTag(value, trueText, falseText) {
    return value ? tag(trueText || 'yes', 'orange') : tag(falseText || 'no', 'default');
  }
  function typeTag(value) { return tag(value || '-', statusColors[value]); }

  // ── HTTP ────────────────────────────────────────────────────────────────
  async function api(path, options) {
    const opts = Object.assign({}, options || {});
    opts.headers = Object.assign({}, opts.headers || {});
    if (opts.body && typeof opts.body !== 'string') {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(opts.body);
    }
    let res;
    try {
      res = await fetch(path, opts);
    } catch (err) {
      throw new Error(`无法连接 API：${err.message}`);
    }
    let payload = null;
    try { payload = await res.json(); } catch (_) { /* non-JSON error page */ }
    if (!res.ok || !payload || payload.ok === false) {
      const err = new Error((payload && payload.error) || `HTTP ${res.status}`);
      err.code = payload && payload.code;
      err.status = res.status;
      throw err;
    }
    return payload.data;
  }

  // ── chrome helpers ──────────────────────────────────────────────────────
  let scrollLocks = 0;
  function lockScroll() {
    scrollLocks++;
    document.body.classList.add('no-scroll');
  }
  function unlockScroll() {
    scrollLocks = Math.max(0, scrollLocks - 1);
    if (scrollLocks === 0) document.body.classList.remove('no-scroll');
  }

  function toast(message, kind) {
    const root = $('#toast-root');
    const el = document.createElement('div');
    el.className = 'toast' + (kind ? ' ' + kind : '');
    el.textContent = message;
    root.appendChild(el);
    setTimeout(() => el.remove(), 3600);
  }
  function showError(err) {
    toast(err && err.message ? err.message : String(err), 'error');
  }

  function pageHead(title, subtitle, actions) {
    return `<div class="page-head">
      <div><h1 class="page-title">${esc(title)}</h1>${subtitle ? `<p class="page-subtitle">${esc(subtitle)}</p>` : ''}</div>
      <div class="page-actions">${actions || ''}</div>
    </div>`;
  }
  function emptyBlock(text, icon) {
    return `<div class="empty"><div class="empty-icon">${icon || '∅'}</div>${esc(text || 'No data')}</div>`;
  }
  function alertBlock(kind, message) {
    return `<div class="alert alert-${kind}"><svg class="icon"><use href="#i-alert"></use></svg><div>${esc(message)}</div></div>`;
  }
  function card(title, desc, body, actions) {
    return `<div class="card">
      <div class="card-head">
        <div><h2 class="card-title">${esc(title)}</h2>${desc ? `<p class="card-desc">${esc(desc)}</p>` : ''}</div>
        ${actions ? `<div class="card-actions">${actions}</div>` : ''}
      </div>
      ${body}
    </div>`;
  }
  function descItem(label, value, opts) {
    const o = opts || {};
    return `<div class="desc-item ${o.full ? 'full' : ''}">
      <div class="desc-label">${esc(label)}</div>
      <div class="desc-value ${o.mono ? 'mono' : ''}">${value == null || value === '' ? '-' : value}</div>
    </div>`;
  }
  function descGrid(items) { return `<div class="desc-grid">${items.join('')}</div>`; }
  function commandBlock(title, commands) {
    return `<div class="cmd-card">
      <div class="cmd-title">${esc(title || 'CLI')}</div>
      ${commands.map(c => `<div class="cmd-row"><code class="cmd-code">${esc(c)}</code><button class="btn btn-sm" data-copy="${esc(c)}">Copy</button></div>`).join('')}
    </div>`;
  }
  function pager(container, total, limit, offset, onChange) {
    const pages = Math.max(1, Math.ceil(total / limit));
    const page = Math.min(pages, Math.floor(offset / limit) + 1);
    container.innerHTML = `<div class="table-status"><span>${fmtInt(total)} rows</span><div class="pager">
      <button class="pager-btn" data-prev ${offset <= 0 ? 'disabled' : ''}>‹</button>
      <span>${page} / ${pages}</span>
      <button class="pager-btn" data-next ${offset + limit >= total ? 'disabled' : ''}>›</button>
    </div></div>`;
    const prev = $('[data-prev]', container);
    const next = $('[data-next]', container);
    if (prev) prev.addEventListener('click', () => { if (offset > 0) onChange(Math.max(0, offset - limit)); });
    if (next) next.addEventListener('click', () => { if (offset + limit < total) onChange(offset + limit); });
  }

  // ── modal ───────────────────────────────────────────────────────────────
  function fieldHtml(f, index) {
    const id = `f_${index}_${f.name}`;
    const value = f.value == null ? '' : f.value;
    let input;
    if (f.type === 'select') {
      input = `<select class="select" id="${id}" name="${esc(f.name)}" ${f.disabled ? 'disabled' : ''}>
        ${(f.options || []).map(o => `<option value="${esc(o.value)}" ${String(o.value) === String(value) ? 'selected' : ''}>${esc(o.label)}</option>`).join('')}
      </select>`;
    } else if (f.type === 'textarea') {
      input = `<textarea class="textarea" id="${id}" name="${esc(f.name)}" placeholder="${esc(f.placeholder || '')}" ${f.disabled ? 'disabled' : ''}>${esc(value)}</textarea>`;
    } else {
      input = `<input class="input" id="${id}" name="${esc(f.name)}" type="${esc(f.type || 'text')}"
        value="${esc(value)}" placeholder="${esc(f.placeholder || '')}"
        ${f.min != null ? `min="${esc(f.min)}"` : ''} ${f.step != null ? `step="${esc(f.step)}"` : ''}
        ${f.disabled ? 'disabled' : ''} ${f.required ? 'required' : ''}>`;
    }
    return `<div class="field ${f.wide ? 'field-wide' : ''}">
      <label for="${id}">${esc(f.label)}${f.required ? ' <span class="req">*</span>' : ''}</label>
      ${input}${f.help ? `<div class="field-help">${esc(f.help)}</div>` : ''}
    </div>`;
  }

  function openFormModal(opts) {
    const fields = opts.fields || [];
    const mask = document.createElement('div');
    mask.className = 'modal-mask';
    mask.innerHTML = `<div class="modal${opts.wide ? ' wide' : ''}" role="dialog" aria-modal="true">
      <div class="modal-head">
        <div><h2 class="modal-title">${esc(opts.title)}</h2>${opts.desc ? `<p class="modal-sub">${esc(opts.desc)}</p>` : ''}</div>
        <button class="icon-btn" data-close type="button" aria-label="Close"><svg class="icon"><use href="#i-x"></use></svg></button>
      </div>
      <form class="modal-body">
        ${fields.length ? `<div class="form-grid">${fields.map(fieldHtml).join('')}</div>` : ''}
        <div class="modal-foot">
          <button class="btn" type="button" data-close>Cancel</button>
          <button class="btn ${opts.danger ? 'btn-danger' : 'btn-primary'}" type="submit">${esc(opts.submitText || 'OK')}</button>
        </div>
      </form>
    </div>`;
    $('#overlay-root').appendChild(mask);
    lockScroll();
    let closed = false;
    function close() {
      if (closed) return;
      closed = true;
      mask.remove();
      unlockScroll();
      document.removeEventListener('keydown', onKey);
    }
    function onKey(e) { if (e.key === 'Escape') close(); }
    document.addEventListener('keydown', onKey);
    mask.addEventListener('click', e => { if (e.target === mask) close(); });
    $$('[data-close]', mask).forEach(b => b.addEventListener('click', close));
    const form = $('form', mask);
    form.addEventListener('submit', async e => {
      e.preventDefault();
      const values = {};
      new FormData(form).forEach((v, k) => { values[k] = v; });
      if (!form.reportValidity()) return;
      const submit = $('button[type="submit"]', form);
      const old = submit.textContent;
      submit.disabled = true;
      submit.textContent = 'Working...';
      try {
        await opts.onSubmit(values, close);
      } catch (err) {
        showError(err);
        submit.disabled = false;
        submit.textContent = old;
      }
    });
    const first = $('input:not([type="hidden"]), select, textarea', form);
    if (first) setTimeout(() => first.focus(), 20);
    return { close };
  }

  function confirmModal(title, message, onConfirm, opts) {
    openFormModal({
      title,
      desc: message,
      submitText: (opts && opts.submitText) || 'Confirm',
      danger: !!(opts && opts.danger),
      onSubmit: async (_values, close) => {
        await onConfirm();
        close();
      },
    });
  }

  // ── drawer ──────────────────────────────────────────────────────────────
  function openDrawer(opts) {
    const tabs = opts.tabs || [];
    if (!tabs.length) return null;
    let active = tabs[0].key;
    const mask = document.createElement('div');
    mask.className = 'drawer-mask';
    mask.innerHTML = `<div class="drawer" role="dialog" aria-modal="true">
      <div class="drawer-head">
        <div><h2 class="drawer-title">${esc(opts.title || 'Details')}</h2>${opts.subtitle ? `<div class="drawer-sub">${opts.subtitle}</div>` : ''}</div>
        <button class="icon-btn" data-close type="button" aria-label="Close"><svg class="icon"><use href="#i-x"></use></svg></button>
      </div>
      <div class="drawer-tabs">${tabs.map(t => `<button class="tab-btn ${t.key === active ? 'active' : ''}" data-tab="${esc(t.key)}" type="button">${esc(t.label)}</button>`).join('')}</div>
      <div class="drawer-body"><div class="loading">Loading...</div></div>
    </div>`;
    $('#overlay-root').appendChild(mask);
    lockScroll();
    let closed = false;
    const body = $('.drawer-body', mask);
    const ctx = {
      close,
      refresh: () => renderTab(active),
      setTitle: (title, subtitle) => {
        $('.drawer-title', mask).textContent = title;
        const sub = $('.drawer-sub', mask);
        if (sub) sub.innerHTML = subtitle || '';
      },
    };
    function close() {
      if (closed) return;
      closed = true;
      mask.remove();
      unlockScroll();
      document.removeEventListener('keydown', onKey);
      if (opts.onClose) opts.onClose();
    }
    function onKey(e) { if (e.key === 'Escape') close(); }
    document.addEventListener('keydown', onKey);
    mask.addEventListener('click', e => { if (e.target === mask) close(); });
    $$('[data-close]', mask).forEach(b => b.addEventListener('click', close));
    async function renderTab(key) {
      active = key;
      $$('[data-tab]', mask).forEach(b => b.classList.toggle('active', b.dataset.tab === key));
      body.innerHTML = '<div class="loading">Loading...</div>';
      const tab = tabs.find(t => t.key === key);
      try {
        await tab.render(body, ctx);
      } catch (err) {
        body.innerHTML = alertBlock('error', err && err.message ? err.message : String(err));
      }
    }
    $$('[data-tab]', mask).forEach(b => b.addEventListener('click', () => renderTab(b.dataset.tab)));
    renderTab(active);
    return ctx;
  }

  // ── core data ───────────────────────────────────────────────────────────
  async function checkHealth() {
    try {
      state.health = await api('/api/health');
      state.online = true;
    } catch (err) {
      state.health = null;
      state.online = false;
    }
    updateConn();
  }

  async function loadCoreData() {
    try {
      state.datasets = await api('/api/datasets');
      state.coreError = '';
    } catch (err) {
      state.datasets = [];
      state.coreError = err.message;
    }
    try {
      state.arcsets = await api('/api/arcsets');
      state.pgAvailable = true;
      state.arcsetError = '';
    } catch (err) {
      state.arcsets = [];
      state.pgAvailable = false;
      state.arcsetError = err.message;
    }
    updateConn();
  }

  function updateConn() {
    const dot = $('#pg-dot');
    const label = $('#pg-label');
    const db = $('#db-label');
    if (!dot || !label) return;
    dot.className = 'conn-dot';
    if (!state.online) {
      dot.classList.add('offline');
      label.textContent = 'API offline';
    } else if (state.health && state.health.postgres) {
      dot.classList.add('online');
      label.textContent = 'PostgreSQL connected';
    } else {
      label.textContent = 'Dataset only · no PG';
    }
    if (db) {
      const dir = state.health && state.health.dataset_db_dir;
      db.textContent = dir || '';
      db.title = dir || '';
    }
  }

  async function refreshAll() {
    await loadCoreData();
  }

  // ── dashboard ───────────────────────────────────────────────────────────
  async function renderDashboardPage() {
    const root = $('#page');
    root.innerHTML = '<div class="loading">Loading...</div>';
    await loadCoreData();
    if (!state.online) {
      root.innerHTML = pageHead('Dashboard', 'packfs metadata console') + alertBlock('error', 'API 离线。请启动 packfs-webui。');
      return;
    }
    const datasets = state.datasets;
    const arcsets = state.arcsets;
    const building = datasets.filter(d => d.status === 'building').length;
    const completed = arcsets.filter(a => a.status === 'completed').length;
    const dataShards = arcsets.reduce((n, a) => n + Number(a.data_shards || 0), 0);
    const ecShards = arcsets.reduce((n, a) => n + Number(a.ec_shards || 0), 0);
    const attention = [];
    arcsets.forEach(a => {
      if (a.health && a.health !== 'ok') attention.push(`${a.name} 健康状态为 ${a.health}`);
      if (a.parity_degraded) attention.push(`${a.name} parity degraded，需要重算 EC`);
    });
    datasets.filter(d => d.status === 'building').slice(0, 4).forEach(d => {
      attention.push(`dataset ${d.name} 仍处于 building，待打包/导入`);
    });

    root.innerHTML = pageHead('Dashboard', '元数据控制台 · 数据面命令由 CLI/worker 执行',
      `<button class="btn" id="dash-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>`)
      + `<div class="stat-grid">
        <div class="stat-card"><div class="stat-title">Datasets</div><div class="stat-value">${fmtInt(datasets.length)}</div><div class="stat-sub">${building} building · ${datasets.length - building} built</div></div>
        <div class="stat-card"><div class="stat-title">Arcsets</div><div class="stat-value">${fmtInt(arcsets.length)}</div><div class="stat-sub">${completed} completed</div></div>
        <div class="stat-card"><div class="stat-title">DATA shards</div><div class="stat-value">${fmtInt(dataShards)}</div><div class="stat-sub">imported into arcsets</div></div>
        <div class="stat-card"><div class="stat-title">EC shards</div><div class="stat-value">${fmtInt(ecShards)}</div><div class="stat-sub">parity metadata</div></div>
      </div>`
      + (state.pgAvailable ? '' : alertBlock('warn', 'PostgreSQL 未连接，arcset 相关页面不可用。'))
      + `<div class="grid-2">
        ${card('Datasets', `${datasets.length} 个 dataset`, datasets.length ? datasetTable(datasets.slice(0, 6), true) : emptyBlock('暂无 dataset', '📦'), `<button class="btn btn-sm" data-nav="datasets">Open</button>`)}
        ${card('Arcsets', `${arcsets.length} 个 arcset`, arcsets.length ? arcsetTable(arcsets.slice(0, 6), true) : emptyBlock(state.pgAvailable ? '暂无 arcset' : '需要 PostgreSQL', '📚'), `<button class="btn btn-sm" data-nav="arcsets">Open</button>`)}
      </div>`
      + card('Attention', '需要处理的元数据状态', attention.length
        ? `<div class="wrap-actions">${attention.map(a => `<span class="tag tag-orange">${esc(a)}</span>`).join('')}</div>`
        : `<div class="alert alert-success"><svg class="icon"><use href="#i-check"></use></svg><div>当前没有待处理项。</div></div>`, '');

    $('#dash-refresh').addEventListener('click', () => renderDashboardPage());
  }

  // ── dataset tables / page ───────────────────────────────────────────────
  function datasetTable(rows, compact) {
    if (!rows.length) return emptyBlock('暂无 dataset', '📦');
    const head = compact
      ? '<tr><th>UID</th><th>Name</th><th>Status</th><th class="num">Files</th><th class="num">Shards</th><th>Actions</th></tr>'
      : '<tr><th>UID</th><th>Name</th><th>Status</th><th class="num">Files</th><th class="num">Size</th><th class="num">Shards</th><th>Format</th><th>Compress</th><th>Actions</th></tr>';
    return `<div class="table-wrap"><table class="compact-table">
      <thead>${head}</thead>
      <tbody>${rows.map(d => {
        const m = d.metadata || {};
        const cells = compact
          ? `<td class="mono" title="${esc(d.uid)}">${esc(shortId(d.uid))}</td>
             <td>${esc(safe(d.name))}</td><td>${statusTag(d.status)}</td>
             <td class="num">${fmtInt(d.file_count || m.num_files)}</td><td class="num">${fmtInt(d.shard_count)}</td>`
          : `<td class="mono" title="${esc(d.uid)}">${esc(shortId(d.uid))}</td>
             <td>${esc(safe(d.name))}</td><td>${statusTag(d.status)}</td>
             <td class="num">${fmtInt(d.file_count || m.num_files)}</td>
             <td class="num">${fmtBytes(d.total_bytes || m.total_bytes)}</td>
             <td class="num">${fmtInt(d.shard_count)}</td>
             <td>${esc(safe(m.format))}</td><td>${esc(safe(m.compress, 'none'))}</td>`;
        return `<tr>${cells}<td><button class="btn btn-sm" data-dataset-view="${esc(d.uid)}">View</button></td></tr>`;
      }).join('')}</tbody></table></div>`;
  }

  async function renderDatasetsPage() {
    const root = $('#page');
    root.innerHTML = '<div class="loading">Loading...</div>';
    await loadCoreData();
    const rows = state.datasets;
    root.innerHTML = pageHead('Datasets', `${rows.length} 个 dataset · 读取 ${safe(state.health && state.health.dataset_db_dir, '--db-dir')}`,
      `<button class="btn" id="ds-refresh-page"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>
       <button class="btn" id="ds-new"><svg class="icon icon-sm"><use href="#i-plus"></use></svg> New Dataset</button>
       <button class="btn btn-primary" id="ds-pipeline"><svg class="icon icon-sm"><use href="#i-plus"></use></svg> New Pipeline</button>`)
      + (state.coreError ? alertBlock('warn', state.coreError) : '')
      + card('Dataset plans', 'New Dataset 只写计划；New Pipeline 串行执行打包、校验和可选 arcset 流程。', datasetTable(rows), '');
    $('#ds-refresh-page').addEventListener('click', () => renderDatasetsPage());
    $('#ds-new').addEventListener('click', openCreateDataset);
    $('#ds-pipeline').addEventListener('click', openPipelineModal);
  }

  function openCreateDataset() {
    openFormModal({
      title: 'New Dataset',
      desc: '扫描源目录，写入 t_file / t_shard(planned) / t_segment。不会生成 shard 文件。',
      submitText: 'Create Plan',
      fields: [
        { name: 'root_dir', label: 'Source root', required: true, wide: true, placeholder: '/data/source' },
        { name: 'name', label: 'Name', placeholder: '默认取目录名' },
        { name: 'shard_root', label: 'Shard root', placeholder: '默认 <db_dir>/<uid>/shard' },
        { name: 'plan_file', label: 'Plan file', wide: true, placeholder: 'optional, absolute path to plan.tsv' },
        { name: 'format', label: 'Format', type: 'select', value: 'bin', options: [{ value: 'bin', label: 'bin' }, { value: 'tar', label: 'tar' }, { value: 'iso', label: 'iso' }] },
        { name: 'compress', label: 'Compress', type: 'select', value: '', options: [{ value: '', label: 'none' }, { value: 'zstd', label: 'zstd' }, { value: 'xz', label: 'xz' }, { value: 'segment:zstd', label: 'segment:zstd' }, { value: 'segment:xz', label: 'segment:xz' }] },
        { name: 'shard_max_bytes', label: 'Shard max bytes', type: 'number', value: '1073741824', min: 1 },
        { name: 'shard_sort_regex', label: 'Sort regex', placeholder: 'optional' },
        { name: 'shard_sort_index', label: 'Sort index', placeholder: 'optional, e.g. 1,2' },
      ],
      onSubmit: async (v, close) => {
        await api('/api/datasets', { method: 'POST', body: {
          root_dir: v.root_dir.trim(),
          name: v.name.trim(),
          shard_root: v.shard_root.trim(),
          plan_file: v.plan_file.trim(),
          format: v.format,
          compress: v.compress,
          shard_max_bytes: parseInt(v.shard_max_bytes, 10) || 0,
          shard_sort_regex: v.shard_sort_regex.trim(),
          shard_sort_index: v.shard_sort_index.trim(),
        }});
        close();
        toast('Dataset 计划已创建');
        await renderDatasetsPage();
      },
    });
  }

  function openPipelineModal() {
    const yesNo = [{ value: 'true', label: 'yes' }, { value: 'false', label: 'no' }];
    openFormModal({
      title: 'New Pipeline',
      desc: '串行执行 dataset/arcset 流程。full_pipeline 需要 PostgreSQL；data-plane 步骤由服务端 packfs CLI 执行。',
      submitText: 'Start',
      wide: true,
      fields: [
        { name: 'type', label: 'Job type', type: 'select', value: 'full_pipeline', options: [
          { value: 'full_pipeline', label: 'full pipeline (dataset + arcset)' },
          { value: 'dataset_pipeline', label: 'dataset only' },
        ] },
        { name: 'root_dir', label: 'Source root', required: true, wide: true, placeholder: '/data/source' },
        { name: 'name', label: 'Dataset name', placeholder: '默认取目录名' },
        { name: 'shard_root', label: 'Shard root', placeholder: '默认 <db_dir>/<uid>/shard' },
        { name: 'plan_file', label: 'Plan file', wide: true, placeholder: 'optional, absolute path to plan.tsv' },
        { name: 'format', label: 'Format', type: 'select', value: 'bin', options: [{ value: 'bin', label: 'bin' }, { value: 'tar', label: 'tar' }, { value: 'iso', label: 'iso' }] },
        { name: 'compress', label: 'Compress', type: 'select', value: '', options: [{ value: '', label: 'none' }, { value: 'zstd', label: 'zstd' }, { value: 'xz', label: 'xz' }, { value: 'segment:zstd', label: 'segment:zstd' }, { value: 'segment:xz', label: 'segment:xz' }] },
        { name: 'shard_max_bytes', label: 'Shard max bytes', type: 'number', value: '1073741824', min: 1 },
        { name: 'group_regex', label: 'Group regex', placeholder: 'optional, e.g. ch([0-9]+)' },
        { name: 'group_index', label: 'Group index', type: 'number', value: '1', min: 0 },
        { name: 'group_size', label: 'Group size', type: 'number', value: '0', min: 0 },
        { name: 'shard_sort_regex', label: 'Sort regex', placeholder: 'optional' },
        { name: 'shard_sort_index', label: 'Sort index', placeholder: 'optional, e.g. 1,2' },
        { name: 'verify_checksum', label: 'Verify checksum', type: 'select', value: 'true', options: yesNo },
        { name: 'export', label: 'Export arcset.json', type: 'select', value: 'false', options: [{ value: 'false', label: 'no' }, { value: 'true', label: 'yes' }] },
        { name: 'arcset_name', label: 'Arcset name', placeholder: 'full pipeline only' },
        { name: 'arcset_target_root', label: 'Arcset target root', placeholder: '/data/arcset' },
        { name: 'arcset_ec', label: 'Arcset EC', type: 'select', value: '4+2', options: [
          { value: '4+2', label: '4+2' }, { value: '8+2', label: '8+2' }, { value: '8+4', label: '8+4' },
          { value: '12+4', label: '12+4' }, { value: '16+6', label: '16+6' }, { value: '8', label: '8 (no EC)' },
        ] },
        { name: 'arcset_groups', label: 'Arcset groups', type: 'number', value: '1', min: 1 },
        { name: 'arcset_layout', label: 'Arcset layout', type: 'select', value: 'raid3', options: [{ value: 'raid3', label: 'raid3' }, { value: 'raid5', label: 'raid5' }] },
        { name: 'arcset_partition_capacity', label: 'Partition capacity', value: '10GB', placeholder: 'e.g. 10GB' },
        { name: 'arcset_shard_max_bytes', label: 'Arcset shard max bytes', type: 'number', value: '1073741824', min: 1 },
      ],
      onSubmit: async (v, close) => {
        const num = (s, fallback) => {
          const n = parseInt(s, 10);
          return Number.isFinite(n) ? n : (fallback || 0);
        };
        const type = v.type;
        const body = {
          type,
          root_dir: v.root_dir.trim(),
          name: v.name.trim(),
          shard_root: v.shard_root.trim(),
          plan_file: v.plan_file.trim(),
          format: v.format,
          compress: v.compress,
          shard_max_bytes: num(v.shard_max_bytes),
          shard_sort_regex: v.shard_sort_regex.trim(),
          shard_sort_index: v.shard_sort_index.trim(),
          group_regex: v.group_regex.trim(),
          group_index: num(v.group_index, 1),
          group_size: num(v.group_size),
          verify_checksum: v.verify_checksum === 'true',
          export: v.export === 'true',
        };
        if (type === 'full_pipeline') {
          if (!v.arcset_name.trim() || !v.arcset_target_root.trim() || !v.arcset_partition_capacity.trim()) {
            throw new Error('full_pipeline requires arcset name, target root and partition capacity');
          }
          body.arcset = {
            name: v.arcset_name.trim(),
            target_root: v.arcset_target_root.trim(),
            ec: v.arcset_ec,
            groups: num(v.arcset_groups, 1),
            layout: v.arcset_layout,
            partition_capacity: v.arcset_partition_capacity.trim(),
            shard_max_bytes: num(v.arcset_shard_max_bytes),
          };
        }
        const res = await api('/api/jobs', { method: 'POST', body });
        close();
        toast('Pipeline 已启动');
        openJobDrawer(res.job_id);
      },
    });
  }

  function jobStepsTable(steps) {
    if (!steps || !steps.length) return emptyBlock('没有步骤', '∅');
    return `<div class="table-wrap"><table class="compact-table">
      <thead><tr><th>Step</th><th>Status</th><th>Started</th><th>Finished</th><th>Result / error</th></tr></thead>
      <tbody>${steps.map(s => {
        let text = '-';
        if (s.error) text = s.error;
        else if (s.result && Object.keys(s.result).length) text = JSON.stringify(s.result);
        return `<tr><td class="mono">${esc(s.name)}</td><td>${statusTag(s.status)}</td>
          <td>${esc(fmtTime(s.started_at))}</td><td>${esc(fmtTime(s.finished_at))}</td>
          <td class="path"><span class="cell-main mono" title="${esc(text)}">${esc(text)}</span></td></tr>`;
      }).join('')}</tbody></table></div>`;
  }

  function openJobDrawer(jobID) {
    let timer = null;
    let closed = false;
    let logOffset = 0;
    let logLines = [];

    async function render(body, ctx) {
      clearTimeout(timer);
      if (closed) return;
      let v;
      try {
        v = await api(`/api/jobs/${encodeURIComponent(jobID)}`);
      } catch (err) {
        body.innerHTML = alertBlock('error', err && err.message ? err.message : String(err));
        return;
      }
      try {
        const data = await api(`/api/jobs/${encodeURIComponent(jobID)}/logs?offset=${logOffset}`);
        if (data.dropped) { logLines = []; logOffset = 0; }
        if (data.lines && data.lines.length) logLines.push(...data.lines);
        logOffset = data.next_offset || logOffset;
      } catch (_) { /* keep the last logs */ }

      ctx.setTitle(`Job ${shortId(jobID)}`, `${esc(v.type)} · ${esc(v.status)}`);
      const result = v.result || {};
      const summary = descGrid([
        descItem('Status', statusTag(v.status)),
        descItem('Type', esc(v.type)),
        descItem('Current step', esc(safe(v.current_step))),
        descItem('Created', esc(fmtTime(v.created_at))),
        descItem('Finished', esc(fmtTime(v.finished_at))),
        descItem('Dataset', result.dataset_uid ? esc(shortId(result.dataset_uid)) : '-', { mono: true }),
      ]);
      const actions = `<button class="btn btn-sm" id="job-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>` +
        (v.status === 'running' ? `<button class="btn btn-sm btn-danger" id="job-cancel">Cancel</button>` : '');
      body.innerHTML = card('Job', '内存 job；WebUI 重启后状态丢失。', summary, actions)
        + (v.error ? alertBlock('error', v.error) : '')
        + card('Steps', '按顺序执行；失败后的步骤为 skipped。', jobStepsTable(v.steps || []))
        + card('Logs', '最多保留最近 2000 行。', `<pre class="code-block" id="job-log" style="max-height:360px;overflow:auto">${esc(logLines.length ? logLines.join('\n') : 'No logs yet.')}</pre>`)
        + `<div class="wrap-actions" style="margin-top:14px">
          ${result.dataset_uid ? '<button class="btn" id="job-view-dataset">View dataset</button>' : ''}
          ${result.arcset_id ? '<button class="btn" id="job-view-arcset">View arcset</button>' : ''}
        </div>`;

      const log = $('#job-log', body);
      if (log) log.scrollTop = log.scrollHeight;
      $('#job-refresh', body).addEventListener('click', () => ctx.refresh());
      const cancel = $('#job-cancel', body);
      if (cancel) cancel.addEventListener('click', () => confirmModal(
        'Cancel job?', '尽力终止当前步骤；已完成步骤不回滚。', async () => {
          await api(`/api/jobs/${encodeURIComponent(jobID)}/cancel`, { method: 'POST' });
          toast('已请求取消');
          await ctx.refresh();
        }, { submitText: 'Cancel job', danger: true }));
      const viewDataset = $('#job-view-dataset', body);
      if (viewDataset) viewDataset.addEventListener('click', () => {
        ctx.close();
        openDatasetDrawer(result.dataset_uid);
      });
      const viewArcset = $('#job-view-arcset', body);
      if (viewArcset) viewArcset.addEventListener('click', () => {
        ctx.close();
        openArcsetDrawer(result.arcset_id);
      });

      if (!closed && v.status === 'running') {
        timer = setTimeout(() => render(body, ctx), 1200);
      }
    }

    openDrawer({
      title: `Job ${shortId(jobID)}`,
      subtitle: 'serial workflow',
      tabs: [{ key: 'job', label: 'Job', render }],
      onClose: () => {
        closed = true;
        clearTimeout(timer);
        if (state.page === 'datasets') renderDatasetsPage();
        else if (state.page === 'arcsets') renderArcsetsPage();
      },
    });
  }

  async function openDatasetDrawer(uid) {
    let info;
    try {
      info = await api(`/api/datasets/${encodeURIComponent(uid)}`);
    } catch (err) {
      showError(err);
      return;
    }
    openDrawer({
      title: `Dataset ${info.name}`,
      subtitle: `<span class="mono">${esc(info.uid)}</span> · ${esc(info.status)}`,
      tabs: [
        { key: 'overview', label: 'Overview', render: (body, ctx) => renderDatasetOverview(body, ctx, uid) },
        { key: 'files', label: 'Files', render: (body, ctx) => renderDatasetFiles(body, ctx, uid) },
        { key: 'shards', label: 'Shards', render: (body, ctx) => renderDatasetShards(body, ctx, uid) },
      ],
      onClose: () => {
        if (state.page === 'datasets') renderDatasetsPage();
        else if (state.page === 'shards') renderShardsPage();
      },
    });
  }

  async function renderDatasetOverview(body, ctx, uid) {
    const info = await api(`/api/datasets/${encodeURIComponent(uid)}`);
    const [planned, packed] = await Promise.all([
      api(`/api/datasets/${encodeURIComponent(uid)}/shards?state=planned&limit=1&offset=0`),
      api(`/api/datasets/${encodeURIComponent(uid)}/shards?state=packed&limit=1&offset=0`),
    ]);
    const m = info.metadata || {};
    const sqlitePath = info.sqlite_path || '';
    const canWrite = info.status !== 'built';
    const commands = [
      `packfs shard pack --dataset-db=${sqlitePath} --dataset-seq=<N> --metadata-out=<dir>`,
      `packfs dataset import-shard --dataset-db=${sqlitePath} --metadata-dir=<dir>`,
      `packfs dataset mark-built --dataset-db=${sqlitePath}`,
      `packfs shard unpack --dataset-db=${sqlitePath} --target-root=<dir>`,
    ];
    body.innerHTML = card('Metadata', 'dataset SQLite + 计划状态', descGrid([
      descItem('Status', statusTag(info.status)),
      descItem('UID', esc(info.uid), { mono: true }),
      descItem('Files', fmtInt(info.file_count)),
      descItem('Total bytes', fmtBytes(info.total_bytes)),
      descItem('Shards', `${fmtInt(packed.total)} packed / ${fmtInt(info.shard_count)} total`),
      descItem('Planned', fmtInt(planned.total)),
      descItem('Format', esc(safe(m.format))),
      descItem('Compress', esc(safe(m.compress, 'none'))),
      descItem('Shard max', fmtBytes(m.shard_max_bytes)),
      descItem('SQLite', esc(sqlitePath), { mono: true, full: true }),
      descItem('Shard root', esc(safe(m.shard_root, info.current_path)), { mono: true, full: true }),
    ]), `<button class="btn btn-sm" id="ds-overview-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>`)
      + `<div class="wrap-actions" style="margin-top:14px">
        <button class="btn btn-primary" id="ds-import" ${canWrite ? '' : 'disabled'}>Import shard metadata</button>
        <button class="btn" id="ds-add-replica" ${canWrite ? '' : 'disabled'}>Add replica</button>
        <button class="btn" id="ds-mark-built" ${info.status === 'building' ? '' : 'disabled'}>Mark built</button>
      </div>`
      + commandBlock('Dataset CLI · copy to worker', commands);

    $('#ds-overview-refresh').addEventListener('click', () => ctx.refresh());
    $('#ds-import').addEventListener('click', () => {
      openFormModal({
        title: 'Import shard metadata',
        desc: '消费 shard pack 输出的 shards.tsv / replicas.tsv。',
        submitText: 'Import',
        fields: [{ name: 'metadata_dir', label: 'Metadata directory', required: true, wide: true, placeholder: '/work/meta/0000' }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/datasets/${encodeURIComponent(uid)}/import-shard`, { method: 'POST', body: { metadata_dir: v.metadata_dir.trim() } });
          close();
          toast(`已导入 ${res.shards || 0} 个 shard / ${res.replicas || 0} 个副本`);
          await refreshAll();
          ctx.refresh();
        },
      });
    });
    $('#ds-add-replica').addEventListener('click', () => {
      openFormModal({
        title: 'Add dataset replica',
        desc: '消费 replicas.tsv，登记 shard copy 后的物理副本。',
        submitText: 'Add',
        fields: [{ name: 'metadata_dir', label: 'Metadata directory', required: true, wide: true, placeholder: '/work/replicas' }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/datasets/${encodeURIComponent(uid)}/add-replica`, { method: 'POST', body: { metadata_dir: v.metadata_dir.trim() } });
          close();
          toast(`已登记 ${res.replicas || 0} 个副本`);
          await refreshAll();
          ctx.refresh();
        },
      });
    });
    $('#ds-mark-built').addEventListener('click', () => {
      confirmModal('Mark dataset built?', '校验全部 packed shard 后冻结 dataset SQLite。此操作不可回退。', async () => {
        const res = await api(`/api/datasets/${encodeURIComponent(uid)}/mark-built`, { method: 'POST', body: {} });
        toast(`已标记 built，共 ${res.shard_count || 0} 个 shard`);
        await refreshAll();
        ctx.refresh();
      }, { submitText: 'Mark built' });
    });
  }

  async function renderDatasetFiles(body, ctx, uid) {
    const limit = 50;
    let offset = 0;
    body.innerHTML = card('Files', '分页读取 dataset SQLite 中的文件清单。', `
      <div class="toolbar"><span class="toolbar-label">Files</span><span class="spacer"></span><button class="btn btn-sm" id="df-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button></div>
      <div id="df-table"></div><div id="df-pager"></div>`, '');
    async function load() {
      const table = $('#df-table', body);
      table.innerHTML = '<div class="loading">Loading...</div>';
      try {
        const data = await api(`/api/datasets/${encodeURIComponent(uid)}/files?limit=${limit}&offset=${offset}`);
        const rows = data.items || [];
        table.innerHTML = rows.length ? `<div class="table-wrap"><table class="compact-table">
          <thead><tr><th>File</th><th class="num">Size</th><th>SHA256</th></tr></thead>
          <tbody>${rows.map(f => `<tr>
            <td class="path"><span class="cell-main mono" title="${esc(f.file_path)}">${esc(f.file_path)}</span></td>
            <td class="num">${fmtBytes(f.file_size)}</td>
            <td class="sha mono">${esc((f.sha256 || '').slice(0, 16) || '-')}</td>
          </tr>`).join('')}</tbody></table></div>` : emptyBlock('该 dataset 没有文件', '📄');
        pager($('#df-pager', body), data.total, limit, offset, next => { offset = next; load(); });
      } catch (err) {
        table.innerHTML = alertBlock('error', err.message);
      }
    }
    $('#df-refresh', body).addEventListener('click', load);
    await load();
  }

  async function renderDatasetShards(body, ctx, uid) {
    const limit = 50;
    let offset = 0;
    let shardState = '';
    let info;
    try {
      info = await api(`/api/datasets/${encodeURIComponent(uid)}`);
    } catch (err) {
      body.innerHTML = alertBlock('error', err.message);
      return;
    }
    body.innerHTML = card('Shards', 'planned → packed → built。打包命令由 CLI 执行。', `
      <div class="toolbar">
        <span class="toolbar-label">State</span>
        <select class="select" id="dsh-state"><option value="">all</option><option value="planned">planned</option><option value="packing">packing</option><option value="packed">packed</option><option value="failed">failed</option></select>
        <span class="spacer"></span>
        <button class="btn btn-sm" id="dsh-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>
      </div>
      <div id="dsh-table"></div><div id="dsh-pager"></div>`, '');
    async function load() {
      const table = $('#dsh-table', body);
      table.innerHTML = '<div class="loading">Loading...</div>';
      try {
        const suffix = shardState ? `&state=${encodeURIComponent(shardState)}` : '';
        const data = await api(`/api/datasets/${encodeURIComponent(uid)}/shards?limit=${limit}&offset=${offset}${suffix}`);
        const rows = data.items || [];
        table.innerHTML = rows.length ? `<div class="table-wrap"><table class="compact-table">
          <thead><tr><th class="num">Seq</th><th>Logical path</th><th>State</th><th class="num">Size</th><th class="num">Segments</th><th class="num">Replicas</th><th>Actions</th></tr></thead>
          <tbody>${rows.map(sh => `<tr>
            <td class="num">${sh.seq}</td>
            <td class="path"><span class="cell-main mono" title="${esc(sh.file_path)}">${esc(sh.file_path)}</span></td>
            <td>${statusTag(sh.state)}</td>
            <td class="num">${fmtBytes(sh.file_size)}</td>
            <td class="num">${fmtInt(sh.segment_count)}</td>
            <td class="num">${fmtInt(sh.replica_count)}</td>
            <td><div class="row-actions">
              <button class="btn btn-sm" data-drawer-dataset-shard="${esc(uid)}:${sh.seq}">Detail</button>
              <button class="btn btn-sm btn-text" data-copy="packfs shard pack --dataset-db=${esc(info.sqlite_path)} --dataset-seq=${sh.seq} --metadata-out=&lt;dir&gt;">Pack cmd</button>
            </div></td>
          </tr>`).join('')}</tbody></table></div>` : emptyBlock('没有匹配的 shard', '🧱');
        $$('[data-drawer-dataset-shard]', table).forEach(btn => btn.addEventListener('click', e => {
          e.stopPropagation();
          const [u, seq] = btn.dataset.drawerDatasetShard.split(':');
          openDatasetShardDrawer(u, Number(seq), load);
        }));
        pager($('#dsh-pager', body), data.total, limit, offset, next => { offset = next; load(); });
      } catch (err) {
        table.innerHTML = alertBlock('error', err.message);
      }
    }
    $('#dsh-state', body).addEventListener('change', e => { shardState = e.target.value; offset = 0; load(); });
    $('#dsh-refresh', body).addEventListener('click', load);
    await load();
  }

  async function openDatasetShardDrawer(uid, seq, onChange) {
    let detail;
    try {
      detail = await api(`/api/datasets/${encodeURIComponent(uid)}/shards/${seq}`);
    } catch (err) { showError(err); return; }
    openDrawer({
      title: `Shard #${seq}`,
      subtitle: `<span class="mono">${esc(detail.file_path)}</span> · ${esc(detail.state)}`,
      tabs: [
        { key: 'overview', label: 'Overview', render: (body, ctx) => renderDatasetShardOverview(body, ctx, uid, seq, onChange) },
        { key: 'segments', label: 'Segments', render: (body, ctx) => renderDatasetShardSegments(body, ctx, uid, seq) },
      ],
    });
  }

  async function renderDatasetShardOverview(body, ctx, uid, seq, onChange) {
    const [detail, info] = await Promise.all([
      api(`/api/datasets/${encodeURIComponent(uid)}/shards/${seq}`),
      api(`/api/datasets/${encodeURIComponent(uid)}`),
    ]);
    const replicas = detail.replicas || [];
    body.innerHTML = card('Shard metadata', '一个逻辑 DATA shard 及其物理副本。', descGrid([
      descItem('Seq', String(detail.seq)),
      descItem('State', statusTag(detail.state)),
      descItem('Size', fmtBytes(detail.file_size)),
      descItem('Segments', fmtInt(detail.segment_count)),
      descItem('SHA256', esc(detail.sha256 || '-'), { mono: true, full: true }),
      descItem('Logical path', esc(detail.file_path), { mono: true, full: true }),
    ]), `<button class="btn btn-sm" id="dsh-o-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>`)
      + card('Replicas', 'physical copies from t_shard_replica', replicas.length ? `<div class="table-wrap"><table class="compact-table">
        <thead><tr><th class="num">ID</th><th>Kind</th><th>Node</th><th>Root</th><th>Rel path</th><th>State</th><th class="num">Priority</th><th>Actions</th></tr></thead>
        <tbody>${replicas.map(r => `<tr>
          <td class="num">${r.id}</td><td>${tag(r.kind, statusColors[r.kind])}</td>
          <td class="mono">${esc(r.node_ip || '-')}</td><td class="path"><span class="cell-main mono" title="${esc(r.root)}">${esc(r.root)}</span></td>
          <td class="path"><span class="cell-main mono" title="${esc(r.rel_path)}">${esc(r.rel_path || '-')}</span></td>
          <td>${statusTag(r.state)}</td><td class="num">${r.priority}</td>
          <td><button class="btn btn-sm btn-danger" data-del-ds-replica="${r.id}">Delete</button></td>
        </tr>`).join('')}</tbody></table></div>` : emptyBlock('没有副本记录', '💾'), '')
      + commandBlock('Shard CLI', [
        `packfs shard pack --dataset-db=${info.sqlite_path} --dataset-seq=${seq} --metadata-out=<dir>`,
        `packfs shard unpack --dataset-db=${info.sqlite_path} --dataset-seq=${seq} --target-root=<dir>`,
      ]);
    $('#dsh-o-refresh', body).addEventListener('click', () => ctx.refresh());
    $$('[data-del-ds-replica]', body).forEach(btn => btn.addEventListener('click', () => {
      confirmModal('Delete replica?', `删除副本 #${btn.dataset.delDsReplica} 的记录，不删除物理文件。`, async () => {
        await api(`/api/datasets/${encodeURIComponent(uid)}/shards/${seq}/replicas/${btn.dataset.delDsReplica}`, { method: 'DELETE' });
        toast('副本记录已删除');
        if (onChange) onChange();
        ctx.refresh();
      }, { submitText: 'Delete', danger: true });
    }));
  }

  async function renderDatasetShardSegments(body, ctx, uid, seq) {
    const limit = 50;
    let offset = 0;
    body.innerHTML = card('Segments', '源文件在 shard 内的字节范围。', `
      <div class="toolbar"><span class="toolbar-label">Segments</span><span class="spacer"></span><button class="btn btn-sm" id="dseg-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button></div>
      <div id="dseg-table"></div><div id="dseg-pager"></div>`, '');
    async function load() {
      const table = $('#dseg-table', body);
      table.innerHTML = '<div class="loading">Loading...</div>';
      try {
        const data = await api(`/api/datasets/${encodeURIComponent(uid)}/shards/${seq}/segments?limit=${limit}&offset=${offset}`);
        const rows = data.items || [];
        table.innerHTML = rows.length ? `<div class="table-wrap"><table class="compact-table">
          <thead><tr><th>File</th><th class="num">Offset</th><th class="num">Size</th><th class="num">Csize</th></tr></thead>
          <tbody>${rows.map(s => `<tr>
            <td class="path"><span class="cell-main mono" title="${esc(s.file_path)}">${esc(s.file_path)}</span></td>
            <td class="num">${fmtInt(s.offset)}</td><td class="num">${fmtInt(s.size)}</td><td class="num">${fmtInt(s.csize)}</td>
          </tr>`).join('')}</tbody></table></div>` : emptyBlock('没有 segment', '📄');
        pager($('#dseg-pager', body), data.total, limit, offset, next => { offset = next; load(); });
      } catch (err) { table.innerHTML = alertBlock('error', err.message); }
    }
    $('#dseg-refresh', body).addEventListener('click', load);
    await load();
  }

  // ── arcset tables / page ────────────────────────────────────────────────
  function arcsetTable(rows, compact) {
    if (!rows.length) return emptyBlock('暂无 arcset', '📚');
    const head = compact
      ? '<tr><th class="num">ID</th><th>Name</th><th>EC</th><th>Status</th><th>Health</th><th>Actions</th></tr>'
      : '<tr><th class="num">ID</th><th>Name</th><th>EC</th><th>Status</th><th>Health</th><th class="num">Datasets</th><th class="num">DATA / EC / PAD</th><th class="num">Used / Raw</th><th>Actions</th></tr>';
    return `<div class="table-wrap"><table class="compact-table">
      <thead>${head}</thead>
      <tbody>${rows.map(a => {
        const m = a.metadata || {};
        const common = `<td class="num">${a.id}</td><td>${esc(safe(a.name))}</td>
          <td class="mono">${esc(safe(m.ec))}</td>
          <td>${statusTag(a.status)} <span class="muted">${esc(a.build_phase && a.build_phase !== 'none' ? a.build_phase : '')}</span></td>
          <td>${statusTag(a.health)}${a.parity_degraded ? ' ' + tag('parity degraded', 'red') : ''}</td>`;
        const cells = compact ? common : common + `<td class="num">${fmtInt(a.dataset_count)}</td>
          <td class="num">${fmtInt(a.data_shards)} / ${fmtInt(a.ec_shards)} / ${fmtInt(a.pad_shards)}</td>
          <td class="num">${fmtBytes(a.used_bytes)} / ${fmtBytes(a.raw_capacity)}</td>`;
        return `<tr>${cells}<td><button class="btn btn-sm" data-arcset-view="${a.id}">View</button></td></tr>`;
      }).join('')}</tbody></table></div>`;
  }

  async function renderArcsetsPage() {
    const root = $('#page');
    root.innerHTML = '<div class="loading">Loading...</div>';
    await loadCoreData();
    const rows = state.arcsets;
    root.innerHTML = pageHead('Arcsets', `${rows.length} 个 arcset · PostgreSQL`,
      `<button class="btn" id="as-refresh-page"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>
       <button class="btn btn-primary" id="as-new"><svg class="icon icon-sm"><use href="#i-plus"></use></svg> New Arcset</button>`)
      + (state.pgAvailable ? '' : alertBlock('warn', state.arcsetError || 'PostgreSQL 未连接。设置 PACKFS_PG_URL 后重启 packfs-webui。'))
      + card('Arcsets', 'EC 容器；append 与 import-* 只写元数据。', arcsetTable(rows), '');
    $('#as-refresh-page').addEventListener('click', () => renderArcsetsPage());
    $('#as-new').addEventListener('click', openCreateArcset);
  }

  function openCreateArcset() {
    openFormModal({
      title: 'New Arcset',
      desc: '创建纠删码容器。dataset 通过 append 关联。',
      submitText: 'Create',
      fields: [
        { name: 'name', label: 'Name', required: true },
        { name: 'target_root', label: 'Target root', required: true, placeholder: '/data/arcset' },
        { name: 'ec', label: 'EC', type: 'select', value: '8+4', options: [
          { value: '8+2', label: '8+2' }, { value: '8+4', label: '8+4' },
          { value: '12+4', label: '12+4' }, { value: '16+6', label: '16+6' }, { value: '8', label: '8 (no EC)' },
        ] },
        { name: 'groups', label: 'Groups', type: 'number', value: '1', min: 1 },
        { name: 'layout', label: 'Layout', type: 'select', value: 'raid3', options: [{ value: 'raid3', label: 'raid3' }, { value: 'raid5', label: 'raid5' }] },
        { name: 'partition_capacity', label: 'Partition capacity', required: true, placeholder: '10GB' },
        { name: 'shard_max_bytes', label: 'Shard max bytes', type: 'number', value: '1073741824', min: 1 },
      ],
      onSubmit: async (v, close) => {
        await api('/api/arcsets', { method: 'POST', body: {
          name: v.name.trim(), target_root: v.target_root.trim(), ec: v.ec,
          groups: parseInt(v.groups, 10) || 1, layout: v.layout,
          partition_capacity: v.partition_capacity.trim(),
          shard_max_bytes: parseInt(v.shard_max_bytes, 10) || 0,
        }});
        close();
        toast('Arcset 已创建');
        await renderArcsetsPage();
      },
    });
  }

  async function openArcsetDrawer(id) {
    let detail;
    try { detail = await api(`/api/arcsets/${id}`); } catch (err) { showError(err); return; }
    openDrawer({
      title: `Arcset ${detail.name}`,
      subtitle: `#${detail.id} · ${esc(detail.status)}/${esc(detail.build_phase || 'none')} · ${esc(detail.health)}`,
      tabs: [
        { key: 'overview', label: 'Overview', render: (body, ctx) => renderArcsetOverview(body, ctx, id) },
        { key: 'datasets', label: 'Datasets', render: (body, ctx) => renderArcsetDatasets(body, ctx, id) },
        { key: 'shards', label: 'Shards', render: (body, ctx) => renderArcsetShards(body, ctx, id) },
        { key: 'stripes', label: 'Stripes', render: (body, ctx) => renderArcsetStripes(body, ctx, id) },
        { key: 'layout', label: 'EC Layout', render: (body, ctx) => renderArcsetLayout(body, ctx, id) },
      ],
      onClose: () => {
        if (state.page === 'arcsets') renderArcsetsPage();
        else if (state.page === 'shards') renderShardsPage();
      },
    });
  }

  async function renderArcsetOverview(body, ctx, id) {
    const detail = await api(`/api/arcsets/${id}`);
    const m = detail.metadata || {};
    const datasets = state.datasets || [];
    const relationOptions = (detail.datasets || []).map(d => ({ value: d.dataset_uid, label: `${d.name} (${d.dataset_key})` }));
    body.innerHTML = card('Arcset metadata', 'PG t_arcset + relation', descGrid([
      descItem('Status', `${statusTag(detail.status)} ${esc(detail.build_phase || '')}`),
      descItem('Health', `${statusTag(detail.health)} ${detail.parity_degraded ? tag('parity degraded', 'red') : ''}`),
      descItem('EC', esc(safe(m.ec))),
      descItem('Groups / layout', `${fmtInt(m.group_count)} / ${esc(safe(m.layout))}`),
      descItem('Datasets', fmtInt(detail.dataset_count)),
      descItem('DATA / EC / PAD', `${fmtInt(detail.data_shards)} / ${fmtInt(detail.ec_shards)} / ${fmtInt(detail.pad_shards)}`),
      descItem('Used', fmtBytes(detail.used_bytes)),
      descItem('Capacity', `${fmtBytes(detail.data_capacity)} data / ${fmtBytes(detail.raw_capacity)} raw`),
      descItem('Target root', esc(safe(detail.current_path)), { mono: true, full: true }),
    ]), `<button class="btn btn-sm" id="as-o-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>`)
      + `<div class="wrap-actions" style="margin-top:14px">
        <button class="btn btn-primary" id="as-append">Append dataset</button>
        <button class="btn" id="as-import-data">Import data</button>
        <button class="btn" id="as-import-shard">Import one shard</button>
        <button class="btn" id="as-import-parity">Import EC/PAD</button>
        <button class="btn" id="as-import-recovered">Import recovered</button>
        <button class="btn" id="as-add-replica">Add replica</button>
        <button class="btn" id="as-validate">Validate</button>
        <button class="btn" id="as-complete">Complete</button>
        <button class="btn" id="as-expand">Expand</button>
        <button class="btn" id="as-export">Export</button>
      </div>`
      + (detail.parity_degraded ? alertBlock('warn', 'parity_degraded=true：该 arcset 有 DATA 位置变化，需重新执行 stripe ec 并 import-parity。') : '')
      + commandBlock('Arcset / data-plane CLI', [
        `packfs arcset import-data --id=${id}`,
        `packfs stripe ec --arcset-id=${id} --group=<g> --stripe-seq=<s> --metadata-out=<dir>`,
        `packfs stripe pad --arcset-id=${id} --group=<g> --stripe-seq=<s> --metadata-out=<dir>`,
        `packfs arcset import-parity --id=${id} --metadata-dir=<dir>`,
        `packfs stripe validate --arcset-id=${id} --group=<g> --stripe-seq=<s>`,
        `packfs stripe recover --arcset-id=${id} --group=<g> --stripe-seq=<s> --metadata-out=<dir>`,
        `packfs arcset import-recovered --id=${id} --metadata-dir=<dir>`,
        `packfs arcset add-replica --id=${id} --metadata-dir=<dir>`,
        `packfs arcset complete --id=${id}`,
        `packfs arcset export --id=${id} --target-root=<dir>`,
      ]);

    $('#as-o-refresh').addEventListener('click', () => ctx.refresh());
    $('#as-append').addEventListener('click', () => {
      if (!datasets.length) { toast('没有可 append 的 dataset', 'error'); return; }
      openFormModal({
        title: 'Append dataset',
        desc: '注册 dataset 计划；不冻结 dataset，不构建 shard。',
        submitText: 'Append',
        fields: [{ name: 'dataset_uid', label: 'Dataset', type: 'select', wide: true, options: datasets.map(d => ({ value: d.uid, label: `${d.name} (${d.status})` })) }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/append`, { method: 'POST', body: { dataset_uid: v.dataset_uid } });
          close(); toast(`Append 完成，dataset_key=${res.dataset_key}`); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-import-data').addEventListener('click', () => {
      openFormModal({
        title: 'Import DATA placement',
        desc: '按 dataset 批量对账/补漏；不移动文件。',
        submitText: 'Import',
        fields: [{ name: 'dataset_uid', label: 'Dataset', type: 'select', wide: true, options: [{ value: '', label: 'All datasets' }, ...relationOptions] }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/import-data`, { method: 'POST', body: v.dataset_uid ? { dataset_uid: v.dataset_uid } : {} });
          close(); toast(`已登记 ${res.imported || 0} 个 DATA placement`); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-import-shard').addEventListener('click', () => {
      if (!relationOptions.length) { toast('该 arcset 尚未 append dataset', 'error'); return; }
      openFormModal({
        title: 'Import one DATA shard',
        desc: '逐 shard 登记 placement；dataset_seq 从 0 开始。',
        submitText: 'Import',
        fields: [
          { name: 'dataset_uid', label: 'Dataset', type: 'select', wide: true, options: relationOptions },
          { name: 'dataset_seq', label: 'Dataset seq', type: 'number', value: '0', min: 0, required: true },
        ],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/import-data`, { method: 'POST', body: { dataset_uid: v.dataset_uid, dataset_seq: parseInt(v.dataset_seq, 10) } });
          close(); toast(`已登记 ${res.imported || 0} 个 DATA placement`); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-import-parity').addEventListener('click', () => {
      openFormModal({
        title: 'Import EC / PAD metadata',
        desc: '消费 stripe ec / stripe pad 的输出目录。',
        submitText: 'Import',
        fields: [{ name: 'metadata_dir', label: 'Metadata directory', required: true, wide: true, placeholder: '/work/ec' }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/import-parity`, { method: 'POST', body: { metadata_dir: v.metadata_dir.trim() } });
          close(); toast(`已导入 ${res.imported || 0} 个 EC/PAD 行`); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-import-recovered').addEventListener('click', () => {
      openFormModal({
        title: 'Import recovered DATA metadata',
        desc: '消费 stripe recover 的 DATA 输出。',
        submitText: 'Import',
        fields: [{ name: 'metadata_dir', label: 'Metadata directory', required: true, wide: true, placeholder: '/work/recovered' }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/import-recovered`, { method: 'POST', body: { metadata_dir: v.metadata_dir.trim() } });
          close(); toast(`已导入 ${res.imported || 0} 个恢复结果`); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-add-replica').addEventListener('click', () => {
      openFormModal({
        title: 'Add arcset replica',
        desc: '消费 replicas.tsv，登记 shard copy 后的物理副本。',
        submitText: 'Add',
        fields: [{ name: 'metadata_dir', label: 'Metadata directory', required: true, wide: true, placeholder: '/work/replicas' }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/add-replica`, { method: 'POST', body: { metadata_dir: v.metadata_dir.trim() } });
          close(); toast(`已登记 ${res.replicas || 0} 个副本`); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-validate').addEventListener('click', () => {
      openFormModal({
        title: 'Validate stripe',
        desc: '只读校验一个 stripe 的 DATA shard；不读取 EC，不更新 health/status。',
        submitText: 'Validate',
        fields: [
          { name: 'group', label: 'Group', type: 'number', value: '0', min: 0, required: true },
          { name: 'stripe_seq', label: 'Stripe seq', type: 'number', value: '0', min: 0, required: true },
        ],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/validate`, { method: 'POST', body: { group: parseInt(v.group, 10), stripe_seq: parseInt(v.stripe_seq, 10) } });
          close(); toast(res.failed > 0 ? `校验失败：${res.failed} 个 DATA shard` : '校验通过'); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-complete').addEventListener('click', async () => {
      const res = await api(`/api/arcsets/${id}/complete`, { method: 'POST' });
      toast(`布局检查通过：${res.shards || 0} 个 shard，${res.stripes || 0} 个 stripe`);
      await refreshAll(); ctx.refresh();
    });
    $('#as-expand').addEventListener('click', () => {
      openFormModal({
        title: 'Expand arcset',
        desc: '增加 partition group；不改变已有 shard。',
        submitText: 'Expand',
        fields: [{ name: 'add_groups', label: 'Add groups', type: 'number', value: '1', min: 1, required: true }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/expand`, { method: 'POST', body: { add_groups: parseInt(v.add_groups, 10) } });
          close(); toast(`扩容完成，group_count=${res.group_count}`); await refreshAll(); ctx.refresh();
        },
      });
    });
    $('#as-export').addEventListener('click', () => {
      openFormModal({
        title: 'Export arcset manifest',
        desc: '要求 completed + health=ok。',
        submitText: 'Export',
        fields: [{ name: 'target_root', label: 'Target root', wide: true, placeholder: '留空使用 arcset 目录' }],
        onSubmit: async (v, close) => {
          const res = await api(`/api/arcsets/${id}/export`, { method: 'POST', body: { target_root: v.target_root.trim() } });
          close(); toast(`manifest: ${res.manifest}`); await refreshAll(); ctx.refresh();
        },
      });
    });
  }

  async function renderArcsetDatasets(body, ctx, id) {
    body.innerHTML = '<div class="loading">Loading...</div>';
    const rows = await api(`/api/arcsets/${id}/datasets`);
    body.innerHTML = card('Datasets', 'r_arcset_dataset_ref', rows.length ? `<div class="table-wrap"><table class="compact-table">
      <thead><tr><th class="num">Order</th><th>Name</th><th>dataset_key</th><th>UID</th><th>SQLite</th></tr></thead>
      <tbody>${rows.map(d => `<tr>
        <td class="num">${d.append_order}</td><td>${esc(d.name)}</td>
        <td class="mono">${esc(d.dataset_key)}</td><td class="mono">${esc(d.dataset_uid)}</td>
        <td class="path"><span class="cell-main mono" title="${esc(d.sqlite_path)}">${esc(d.sqlite_path)}</span></td>
      </tr>`).join('')}</tbody></table></div>` : emptyBlock('尚未 append dataset', '📦'), '');
  }

  async function renderArcsetShards(body, ctx, id) {
    const limit = 50;
    let offset = 0;
    let type = '';
    let group = '';
    let stripe = '';
    let pos = '';
    body.innerHTML = card('Arcset shards', 'DATA / EC / PAD from PG t_shard.', `
      <div class="toolbar">
        <span class="toolbar-label">Type</span>
        <select class="select" id="ash-type"><option value="">all</option><option value="DATA">DATA</option><option value="EC">EC</option><option value="PAD">PAD</option></select>
        <span class="toolbar-label">Group</span><input class="input" id="ash-group" placeholder="all" style="width:74px">
        <span class="toolbar-label">Stripe</span><input class="input" id="ash-stripe" placeholder="all" style="width:74px">
        <span class="toolbar-label">Pos</span><input class="input" id="ash-pos" placeholder="all" style="width:64px">
        <span class="spacer"></span>
        <button class="btn btn-sm" id="ash-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>
      </div>
      <div id="ash-table"></div><div id="ash-pager"></div>`, '');
    async function load() {
      const table = $('#ash-table', body);
      table.innerHTML = '<div class="loading">Loading...</div>';
      try {
        const q = new URLSearchParams({ limit, offset });
        if (type) q.set('type', type);
        if (group !== '') q.set('group', group);
        if (stripe !== '') q.set('stripe_seq', stripe);
        if (pos !== '') q.set('pos', pos);
        const data = await api(`/api/arcsets/${id}/shards?${q.toString()}`);
        const rows = data.items || [];
        table.innerHTML = rows.length ? `<div class="table-wrap"><table class="compact-table">
          <thead><tr><th>Type</th><th class="num">G / S / P</th><th class="num">Partition</th><th>Logical path</th><th class="num">Size</th><th>Dataset</th><th>Actions</th></tr></thead>
          <tbody>${rows.map(sh => `<tr>
            <td>${typeTag(sh.type)}</td>
            <td class="num">${sh.group_no == null ? '-' : sh.group_no} / ${sh.stripe_seq == null ? '-' : sh.stripe_seq} / ${sh.pos == null ? '-' : sh.pos}</td>
            <td class="num">${sh.partition == null ? '-' : sh.partition}</td>
            <td class="path"><span class="cell-main mono" title="${esc(sh.file_path)}">${esc(sh.file_path)}</span></td>
            <td class="num">${fmtBytes(sh.file_size)}</td>
            <td>${esc(sh.dataset_key || '-')} ${sh.seq == null ? '' : '#' + sh.seq}</td>
            <td><button class="btn btn-sm" data-drawer-arcset-shard="${id}:${sh.id}">Detail</button></td>
          </tr>`).join('')}</tbody></table></div>` : emptyBlock('没有匹配的 shard', '🧱');
        $$('[data-drawer-arcset-shard]', table).forEach(btn => btn.addEventListener('click', e => {
          e.stopPropagation();
          const [arcID, shardID] = btn.dataset.drawerArcsetShard.split(':');
          openArcsetShardDrawer(Number(arcID), Number(shardID), load);
        }));
        pager($('#ash-pager', body), data.total, limit, offset, next => { offset = next; load(); });
      } catch (err) { table.innerHTML = alertBlock('error', err.message); }
    }
    const reset = () => { offset = 0; load(); };
    $('#ash-type', body).addEventListener('change', e => { type = e.target.value; reset(); });
    $('#ash-group', body).addEventListener('change', e => { group = e.target.value.trim(); reset(); });
    $('#ash-stripe', body).addEventListener('change', e => { stripe = e.target.value.trim(); reset(); });
    $('#ash-pos', body).addEventListener('change', e => { pos = e.target.value.trim(); reset(); });
    $('#ash-refresh', body).addEventListener('click', load);
    await load();
  }

  async function renderArcsetStripes(body, ctx, id) {
    let stateFilter = '';
    body.innerHTML = card('Stripes', 't_stripe + v_stripe；只读', `
      <div class="toolbar">
        <span class="toolbar-label">State</span>
        <select class="select" id="ast-state">
          <option value="">all</option><option value="open">open</option>
          <option value="full">full</option><option value="ec_ready">ec_ready</option>
          <option value="stale">stale</option>
        </select>
        <span class="spacer"></span>
        <button class="btn btn-sm" id="ast-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>
      </div><div id="ast-table"></div>`, '');

    async function load() {
      const table = $('#ast-table', body);
      table.innerHTML = '<div class="loading">Loading...</div>';
      const q = new URLSearchParams({ limit: '200' });
      if (stateFilter) q.set('state', stateFilter);
      const res = await api(`/api/arcsets/${id}/stripes?${q}`);
      const rows = res.stripes || [];
      table.innerHTML = rows.length ? `<div class="table-wrap"><table class="compact-table">
        <thead><tr><th class="num">Group</th><th class="num">Stripe</th><th class="num">DATA</th>
        <th class="num">PAD</th><th class="num">EC</th><th class="num">Padded</th>
        <th>EC state</th><th>State</th><th>Actions</th></tr></thead>
        <tbody>${rows.map(st => `<tr>
          <td class="num">${st.group_no}</td><td class="num">${st.stripe_seq}</td>
          <td class="num">${st.data_count}</td><td class="num">${st.pad_count}</td>
          <td class="num">${st.ec_count}</td><td class="num">${fmtBytes(st.padded_size)}</td>
          <td>${statusTag(st.ec_state)}</td><td>${statusTag(st.state)}</td>
          <td><button class="btn btn-sm" data-stripe-show="${st.group_no}:${st.stripe_seq}">Show</button></td>
        </tr>`).join('')}</tbody></table></div>` : emptyBlock('暂无 stripe', '🛡️');
      $$('[data-stripe-show]', table).forEach(btn => btn.addEventListener('click', () => {
        const [g, s] = btn.dataset.stripeShow.split(':').map(Number);
        openArcsetStripe(id, g, s);
      }));
    }
    $('#ast-state', body).addEventListener('change', e => { stateFilter = e.target.value; load(); });
    $('#ast-refresh', body).addEventListener('click', load);
    await load();
  }

  async function openArcsetStripe(id, group, seq) {
    let detail;
    try {
      detail = await api(`/api/arcsets/${id}/stripes/${group}/${seq}`);
    } catch (err) { showError(err); return; }
    openDrawer({
      title: `Stripe G${group} · S${seq}`,
      subtitle: `padded=${fmtBytes(detail.padded_size)} · ec_state=${esc(detail.ec_state)} · ${esc(detail.state)}`,
      tabs: [{ key: 'layout', label: 'Layout', render: (body) => {
        const positions = (detail.positions || []).map(p => `<tr>
          <td class="num">${p.pos}</td><td>${typeTag(p.type)}</td>
          <td class="path"><span class="cell-main mono" title="${esc(p.logical_path || '')}">${esc(p.logical_path || '-')}</span></td>
          <td class="num">${fmtBytes(p.file_size)}</td><td class="mono">${esc(p.sha256 || '-')}</td>
          <td class="num">${p.replicas}</td><td class="num">${p.online} / ${p.offline} / ${p.staging}</td>
        </tr>`).join('');
        body.innerHTML = card('Positions', `k+m=0..${(detail.positions || []).length - 1}`,
          `<div class="table-wrap"><table class="compact-table">
            <thead><tr><th class="num">Pos</th><th>Type</th><th>Path</th><th class="num">Size</th>
            <th>SHA256</th><th class="num">Replicas</th><th class="num">online / offline / staging</th></tr></thead>
            <tbody>${positions || '<tr><td colspan="7">no positions</td></tr>'}</tbody></table></div>`, '')
          + commandBlock('Stripe CLI', [
            `packfs stripe show --arcset-id=${id} --group=${group} --stripe-seq=${seq} --json`,
            `packfs stripe validate --arcset-id=${id} --group=${group} --stripe-seq=${seq}`,
          ]);
      }}],
    });
  }

  async function renderArcsetLayout(body, ctx, id) {
    body.innerHTML = '<div class="loading">Loading...</div>';
    const plan = await api(`/api/arcsets/${id}/plan`);
    if (!plan.stripes || !plan.stripes.length) {
      body.innerHTML = card('EC layout', '尚无 shard，先执行 append / import-data。', emptyBlock('暂无条带布局', '🛡️'), '');
      return;
    }
    const stripes = plan.stripes.map(st => {
      const data = (st.data || []).map(d => `<div class="stripe-block data" title="${esc(d.file_path)}">D${d.position}</div>`).join('');
      const ec = (st.ec || []).map(e => e.type === 'PAD'
        ? `<div class="stripe-block pad" title="${esc(e.name)}">PAD</div>`
        : `<div class="stripe-block ec" title="${esc(e.name)}">E${e.position}</div>`).join('');
      return `<div class="stripe"><span class="stripe-label">G${st.group} · S${st.seq}</span><div class="stripe-blocks">${data}${ec}</div><span class="stripe-summary">${(st.data || []).length} data · ${(st.ec || []).length} parity/pad</span></div>`;
    }).join('');
    body.innerHTML = card('EC layout', `RS(${plan.k}+${plan.m}) · 只读预览；编码与恢复由 CLI 执行。`, `
      <div class="legend">
        <span class="legend-item"><span class="legend-swatch data"></span>DATA</span>
        <span class="legend-item"><span class="legend-swatch ec"></span>EC</span>
        <span class="legend-item"><span class="legend-swatch pad"></span>PAD</span>
      </div>${stripes}`, '');
  }

  async function openArcsetShardDrawer(id, shardID, onChange) {
    let detail;
    try { detail = await api(`/api/arcsets/${id}/shards/${shardID}`); } catch (err) { showError(err); return; }
    openDrawer({
      title: `Arcset shard #${shardID}`,
      subtitle: `<span class="mono">${esc(detail.file_path)}</span> · ${esc(detail.type)}`,
      tabs: [{ key: 'overview', label: 'Overview', render: (body, ctx) => renderArcsetShardOverview(body, ctx, id, shardID, onChange) }],
    });
  }

  async function renderArcsetShardOverview(body, ctx, id, shardID, onChange) {
    const detail = await api(`/api/arcsets/${id}/shards/${shardID}`);
    const replicas = detail.replicas || [];
    const p = detail.partition == null ? '<P>' : detail.partition;
    const s = detail.stripe_seq == null ? '<S>' : detail.stripe_seq;
    const pos = detail.pos == null ? '<P>' : detail.pos;
    const g = detail.group_no == null ? '<G>' : detail.group_no;
    body.innerHTML = card('Shard metadata', 'PG t_shard + t_shard_replica.', descGrid([
      descItem('Type', typeTag(detail.type)),
      descItem('Dataset', esc(detail.dataset_key || '-')),
      descItem('G / S / P', `${detail.group_no == null ? '-' : detail.group_no} / ${detail.stripe_seq == null ? '-' : detail.stripe_seq} / ${detail.pos == null ? '-' : detail.pos}`),
      descItem('Partition', detail.partition == null ? '-' : String(detail.partition)),
      descItem('Size', fmtBytes(detail.file_size)),
      descItem('SHA256', esc(detail.sha256 || '-'), { mono: true }),
      descItem('Logical path', esc(detail.file_path), { mono: true, full: true }),
    ]), `<button class="btn btn-sm" id="ash-o-refresh"><svg class="icon icon-sm"><use href="#i-refresh"></use></svg> Refresh</button>`)
      + card('Replicas', 'physical copies', replicas.length ? `<div class="table-wrap"><table class="compact-table">
        <thead><tr><th class="num">ID</th><th>Kind</th><th>Node</th><th>Root</th><th>Rel path</th><th>State</th><th class="num">Priority</th><th>Actions</th></tr></thead>
        <tbody>${replicas.map(r => `<tr>
          <td class="num">${r.id}</td><td>${tag(r.kind, statusColors[r.kind])}</td>
          <td class="mono">${esc(r.node_ip || '-')}</td><td class="path"><span class="cell-main mono" title="${esc(r.root)}">${esc(r.root)}</span></td>
          <td class="path"><span class="cell-main mono" title="${esc(r.rel_path)}">${esc(r.rel_path || '-')}</span></td>
          <td>${statusTag(r.state)}</td><td class="num">${r.priority}</td>
          <td><button class="btn btn-sm btn-danger" data-del-as-replica="${r.id}">Delete</button></td>
        </tr>`).join('')}</tbody></table></div>` : emptyBlock('没有副本记录', '💾'), '')
      + commandBlock('Shard CLI', [
        `packfs shard path --arcset-id=${id} --partition=${p} --stripe-seq=${s} --pos=${pos} --json`,
        `packfs shard copy --arcset-id=${id} --partition=${p} --stripe-seq=${s} --pos=${pos} --to-kind=node --to-node=<ip> --to-root=<dir> --metadata-out=<dir>`,
        `packfs stripe recover --arcset-id=${id} --group=${g} --stripe-seq=${s} --metadata-out=<dir>`,
        `packfs arcset add-replica --id=${id} --metadata-dir=<dir>`,
      ]);
    $('#ash-o-refresh', body).addEventListener('click', () => ctx.refresh());
    $$('[data-del-as-replica]', body).forEach(btn => btn.addEventListener('click', () => {
      confirmModal('Delete replica?', `删除副本 #${btn.dataset.delAsReplica} 的记录，不删除物理文件。`, async () => {
        await api(`/api/arcsets/${id}/shards/${shardID}/replicas/${btn.dataset.delAsReplica}`, { method: 'DELETE' });
        toast('副本记录已删除');
        if (onChange) onChange();
        ctx.refresh();
      }, { submitText: 'Delete', danger: true });
    }));
  }

  // ── global shards page ──────────────────────────────────────────────────
  async function renderShardsPage() {
    const root = $('#page');
    root.innerHTML = '<div class="loading">Loading...</div>';
    await loadCoreData();
    root.innerHTML = pageHead('Shards', '跨 dataset / arcset 查询逻辑 shard 与副本')
      + card('Query', '选择作用域后加载分页结果。', `
        <div class="form-grid">
          <div class="field"><label>Scope</label><select class="select" id="g-scope"><option value="dataset">Dataset</option><option value="arcset">Arcset</option></select></div>
          <div class="field"><label>Target</label><select class="select" id="g-target"></select></div>
          <div class="field" id="g-ds-state-wrap"><label>State</label><select class="select" id="g-ds-state"><option value="">all</option><option value="planned">planned</option><option value="packing">packing</option><option value="packed">packed</option><option value="failed">failed</option></select></div>
          <div class="field hidden" id="g-as-type-wrap"><label>Type</label><select class="select" id="g-as-type"><option value="">all</option><option value="DATA">DATA</option><option value="EC">EC</option><option value="PAD">PAD</option></select></div>
          <div class="field hidden" id="g-as-group-wrap"><label>Group</label><input class="input" id="g-as-group" placeholder="all"></div>
          <div class="field hidden" id="g-as-stripe-wrap"><label>Stripe seq</label><input class="input" id="g-as-stripe" placeholder="all"></div>
          <div class="field hidden" id="g-as-pos-wrap"><label>Position</label><input class="input" id="g-as-pos" placeholder="all"></div>
          <div class="field" style="justify-content:flex-end"><button class="btn btn-primary" id="g-query">Query</button></div>
        </div>`, '')
      + card('Results', '分页读取', '<div id="g-table"></div><div id="g-pager"></div>', '');
    const scope = $('#g-scope');
    const target = $('#g-target');
    const limit = 50;
    let offset = 0;
    let lastRows = [];
    let lastKind = 'dataset';

    function refreshTargets() {
      const kind = scope.value;
      const rows = kind === 'dataset' ? state.datasets : state.arcsets;
      target.innerHTML = rows.length ? rows.map(x => kind === 'dataset'
        ? `<option value="${esc(x.uid)}">${esc(x.name)} (${esc(shortId(x.uid))})</option>`
        : `<option value="${x.id}">#${x.id} ${esc(x.name)}</option>`).join('') : '<option value="">No data</option>';
      const isDS = kind === 'dataset';
      ['#g-ds-state-wrap'].forEach(s => $(s).classList.toggle('hidden', !isDS));
      ['#g-as-type-wrap', '#g-as-group-wrap', '#g-as-stripe-wrap', '#g-as-pos-wrap'].forEach(s => $(s).classList.toggle('hidden', isDS));
    }
    async function load() {
      const table = $('#g-table');
      const kind = scope.value;
      lastKind = kind;
      offset = 0;
      if (!target.value) { table.innerHTML = emptyBlock('没有可查询对象', '∅'); return; }
      table.innerHTML = '<div class="loading">Loading...</div>';
      try {
        let data;
        if (kind === 'dataset') {
          const st = $('#g-ds-state').value;
          const q = new URLSearchParams({ limit, offset });
          if (st) q.set('state', st);
          data = await api(`/api/datasets/${encodeURIComponent(target.value)}/shards?${q.toString()}`);
        } else {
          const q = new URLSearchParams({ limit, offset });
          const t = $('#g-as-type').value; if (t) q.set('type', t);
          const g = $('#g-as-group').value.trim(); if (g) q.set('group', g);
          const s = $('#g-as-stripe').value.trim(); if (s) q.set('stripe_seq', s);
          const p = $('#g-as-pos').value.trim(); if (p) q.set('pos', p);
          data = await api(`/api/arcsets/${target.value}/shards?${q.toString()}`);
        }
        lastRows = data.items || [];
        table.innerHTML = lastRows.length ? (kind === 'dataset' ? datasetShardTable(lastRows) : arcsetShardTable(lastRows)) : emptyBlock('没有匹配的 shard', '🧱');
        pager($('#g-pager'), data.total, limit, offset, next => { offset = next; loadPage(); });
      } catch (err) { table.innerHTML = alertBlock('error', err.message); }
    }
    async function loadPage() {
      const kind = lastKind;
      if (!target.value) return;
      try {
        let data;
        if (kind === 'dataset') {
          const st = $('#g-ds-state').value;
          const q = new URLSearchParams({ limit, offset });
          if (st) q.set('state', st);
          data = await api(`/api/datasets/${encodeURIComponent(target.value)}/shards?${q.toString()}`);
        } else {
          const q = new URLSearchParams({ limit, offset });
          const t = $('#g-as-type').value; if (t) q.set('type', t);
          const g = $('#g-as-group').value.trim(); if (g) q.set('group', g);
          const s = $('#g-as-stripe').value.trim(); if (s) q.set('stripe_seq', s);
          const p = $('#g-as-pos').value.trim(); if (p) q.set('pos', p);
          data = await api(`/api/arcsets/${target.value}/shards?${q.toString()}`);
        }
        lastRows = data.items || [];
        $('#g-table').innerHTML = lastRows.length ? (kind === 'dataset' ? datasetShardTable(lastRows) : arcsetShardTable(lastRows)) : emptyBlock('没有匹配的 shard', '🧱');
        pager($('#g-pager'), data.total, limit, offset, next => { offset = next; loadPage(); });
      } catch (err) { $('#g-table').innerHTML = alertBlock('error', err.message); }
    }
    function datasetShardTable(rows) {
      return `<div class="table-wrap"><table class="compact-table">
        <thead><tr><th class="num">Seq</th><th>Logical path</th><th>State</th><th class="num">Size</th><th class="num">Segments</th><th class="num">Replicas</th><th>Actions</th></tr></thead>
        <tbody>${rows.map(s => `<tr><td class="num">${s.seq}</td>
          <td class="path"><span class="cell-main mono">${esc(s.file_path)}</span></td>
          <td>${statusTag(s.state)}</td><td class="num">${fmtBytes(s.file_size)}</td>
          <td class="num">${fmtInt(s.segment_count)}</td><td class="num">${fmtInt(s.replica_count)}</td>
          <td><button class="btn btn-sm" data-dataset-shard="${esc(target.value)}:${s.seq}">Detail</button></td></tr>`).join('')}</tbody></table></div>`;
    }
    function arcsetShardTable(rows) {
      return `<div class="table-wrap"><table class="compact-table">
        <thead><tr><th>Type</th><th class="num">G / S / P</th><th class="num">Partition</th><th>Logical path</th><th class="num">Size</th><th>Dataset</th><th>Actions</th></tr></thead>
        <tbody>${rows.map(s => `<tr><td>${typeTag(s.type)}</td>
          <td class="num">${s.group_no == null ? '-' : s.group_no} / ${s.stripe_seq == null ? '-' : s.stripe_seq} / ${s.pos == null ? '-' : s.pos}</td>
          <td class="num">${s.partition == null ? '-' : s.partition}</td>
          <td class="path"><span class="cell-main mono">${esc(s.file_path)}</span></td>
          <td class="num">${fmtBytes(s.file_size)}</td><td>${esc(s.dataset_key || '-')}</td>
          <td><button class="btn btn-sm" data-arcset-shard="${target.value}:${s.id}">Detail</button></td></tr>`).join('')}</tbody></table></div>`;
    }
    scope.addEventListener('change', () => { refreshTargets(); load(); });
    target.addEventListener('change', load);
    $('#g-query').addEventListener('click', load);
    refreshTargets();
    await load();
  }

  // ── filesystem page ─────────────────────────────────────────────────────
  async function renderFilesystemPage() {
    const root = $('#page');
    root.innerHTML = '<div class="loading">Loading...</div>';
    await loadCoreData();
    let mounts = [];
    try { mounts = await api('/api/fs/mounts'); } catch (err) { mounts = []; }
    const dsOptions = state.datasets.map(d => `<option value="${esc(d.uid)}">${esc(d.name)} (${esc(shortId(d.uid))})</option>`).join('');
    const asOptions = state.arcsets.map(a => `<option value="${a.id}">#${a.id} ${esc(a.name)}</option>`).join('');
    root.innerHTML = pageHead('Filesystem', '只读挂载列表与 fsck；挂载/卸载由 CLI 执行')
      + card('Mounts', '来自 packfs-webui 所在节点的 OS 挂载表', mounts.length ? `<div class="table-wrap"><table class="compact-table">
        <thead><tr><th>Mount point</th><th>Type</th><th>Target</th><th>FSType</th></tr></thead>
        <tbody>${mounts.map(m => `<tr><td class="mono">${esc(m.mount_point)}</td><td>${esc(m.type)}</td><td class="mono">${esc(m.target)}</td><td>${esc(m.fstype || '-')}</td></tr>`).join('')}</tbody></table></div>` : emptyBlock('没有 packfs 挂载', '🗂️'), '<button class="btn btn-sm" id="fs-refresh">Refresh</button>')
      + card('fsck', '只读检查 dataset 或 arcset。', `
        <div class="form-grid">
          <div class="field"><label>Target</label><select class="select" id="fs-type"><option value="dataset">Dataset</option><option value="arcset">Arcset</option></select></div>
          <div class="field"><label>Object</label><select class="select" id="fs-target"></select></div>
          <div class="field"><label>Options</label><div class="check-row"><label><input type="checkbox" id="fs-checksum"> SHA256</label><label><input type="checkbox" id="fs-ec"> EC stripes</label></div></div>
          <div class="field" style="justify-content:flex-end"><button class="btn btn-primary" id="fs-run">Run fsck</button></div>
        </div>
        <div id="fs-result" style="margin-top:14px"></div>`, '')
      + commandBlock('Mount CLI', [
        'packfs fs mount --source-root=<dataset-dir> --mount-point=<mnt>',
        'packfs fs mount --dataset-db=<path>/<uid>.db --mount-point=<mnt>',
        'packfs fs mount --arcset-id=<id> --dataset-db-dir=<dataset-dir> --mount-point=<mnt>',
        'packfs fs umount --mount-point=<mnt>',
      ]);
    function refreshTargets() {
      const kind = $('#fs-type').value;
      const sel = $('#fs-target');
      sel.innerHTML = kind === 'dataset' ? (dsOptions || '<option value="">No dataset</option>') : (asOptions || '<option value="">No arcset</option>');
    }
    $('#fs-type').addEventListener('change', refreshTargets);
    $('#fs-refresh').addEventListener('click', () => renderFilesystemPage());
    refreshTargets();
    $('#fs-run').addEventListener('click', async () => {
      const kind = $('#fs-type').value;
      const target = $('#fs-target').value;
      if (!target) { toast('没有可检查对象', 'error'); return; }
      const body = { checksum: $('#fs-checksum').checked, ec: $('#fs-ec').checked };
      if (kind === 'dataset') body.dataset_uid = target; else body.arcset_id = Number(target);
      const result = $('#fs-result');
      result.innerHTML = '<div class="loading">Running fsck...</div>';
      try {
        const r = await api('/api/fs/fsck', { method: 'POST', body });
        const issues = r.issues || [];
        result.innerHTML = `<div class="alert ${r.ok ? 'alert-success' : 'alert-error'}"><svg class="icon"><use href="#${r.ok ? 'i-check' : 'i-alert'}"></use></svg><div>
          <strong>${r.ok ? '检查通过' : '发现问题'}</strong> · ${esc(r.target)} · shards=${fmtInt(r.shards)} · files=${fmtInt(r.files)} · issues=${issues.length}
        </div></div>` + (issues.length ? `<div class="table-wrap"><table class="compact-table">
          <thead><tr><th>Kind</th><th>Path</th><th>Detail</th></tr></thead>
          <tbody>${issues.map(i => `<tr><td>${esc(i.kind)}</td><td class="mono">${esc(i.path || '-')}</td><td>${esc(i.detail)}</td></tr>`).join('')}</tbody>
        </table></div>` : '');
      } catch (err) { result.innerHTML = alertBlock('error', err.message); }
    });
  }

  // ── navigation / events ─────────────────────────────────────────────────
  function renderPage(page) {
    state.page = page;
    $$('.menu-item').forEach(b => b.classList.toggle('active', b.dataset.page === page));
    if (page === 'dashboard') return renderDashboardPage();
    if (page === 'datasets') return renderDatasetsPage();
    if (page === 'arcsets') return renderArcsetsPage();
    if (page === 'shards') return renderShardsPage();
    if (page === 'filesystem') return renderFilesystemPage();
    return renderDashboardPage();
  }

  function navigate(page) {
    if (!pages.includes(page)) page = 'dashboard';
    if (location.hash === '#/' + page) {
      renderPage(page);
    } else {
      location.hash = '#/' + page;
    }
  }

  function route() {
    let page = (location.hash || '').replace(/^#\//, '');
    if (!pages.includes(page)) page = 'dashboard';
    renderPage(page);
  }

  function bindEvents() {
    $$('.menu-item').forEach(btn => btn.addEventListener('click', () => navigate(btn.dataset.page)));
    window.addEventListener('hashchange', route);
    document.addEventListener('click', async e => {
      const copy = e.target.closest('[data-copy]');
      if (copy) {
        e.preventDefault();
        try {
          await navigator.clipboard.writeText(copy.dataset.copy || '');
          toast('命令已复制');
        } catch (_) {
          toast('复制失败，请手动选择命令', 'error');
        }
        return;
      }
      const nav = e.target.closest('[data-nav]');
      if (nav) { navigate(nav.dataset.nav); return; }
      const ds = e.target.closest('[data-dataset-view]');
      if (ds) { openDatasetDrawer(ds.dataset.datasetView); return; }
      const as = e.target.closest('[data-arcset-view]');
      if (as) { openArcsetDrawer(as.dataset.arcsetView); return; }
      const dsh = e.target.closest('[data-dataset-shard]');
      if (dsh) {
        const [uid, seq] = dsh.dataset.datasetShard.split(':');
        const refresh = () => { if (state.page === 'shards') renderShardsPage(); };
        openDatasetShardDrawer(uid, Number(seq), refresh);
        return;
      }
      const ash = e.target.closest('[data-arcset-shard]');
      if (ash) {
        const [id, shardID] = ash.dataset.arcsetShard.split(':');
        const refresh = () => { if (state.page === 'shards') renderShardsPage(); };
        openArcsetShardDrawer(Number(id), Number(shardID), refresh);
      }
    });
  }

  async function init() {
    bindEvents();
    await checkHealth();
    await loadCoreData();
    route();
  }

  init();
})();
