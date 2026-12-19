import {
  App,
  applyDocumentTheme,
  applyHostStyleVariables,
} from '@modelcontextprotocol/ext-apps';
import { z } from 'zod';

interface TriageItem {
  fingerprint: string;
  stage: string;
  severity: string;
  package: string;
  file: string;
  line: number;
  symbol?: string;
  message: string;
  dismissed: boolean;
}

interface StageSummary {
  stage: string;
  status: string;
  duration_ms: number;
  findings: number;
  note?: string;
}

interface GateboardRun {
  timestamp: string;
  scope: string;
  check_only: boolean;
  packages: string[];
  duration_ms: number;
  stages: StageSummary[];
  items: TriageItem[];
}

interface TestFailure {
  package: string;
  test: string;
  elapsed_sec: number;
  output: string;
}

interface BenchResult {
  name: string;
  iterations: number;
  ns_per_op: number;
  bytes_per_op: number;
  allocs_per_op: number;
  delta_ns_pct?: number;
  delta_bytes_pct?: number;
  delta_alloc_pct?: number;
}

interface TestRun {
  timestamp: string;
  level: string;
  scope: string;
  packages: string[];
  duration_ms: number;
  passed: number;
  failed: number;
  skipped: number;
  failures?: TestFailure[];
  benchmarks?: BenchResult[];
  mutants?: TriageItem[];
  note?: string;
}

interface LineSpan {
  start_line: number;
  end_line: number;
  stmts: number;
}

interface FnCoverage {
  package: string;
  file: string;
  func: string;
  start_line: number;
  end_line: number;
  stmts: number;
  covered: number;
  coverage_pct: number;
  uncovered_spans?: LineSpan[];
  mutants_alive?: number;
  dead?: boolean;
}

interface UIState {
  last_build?: GateboardRun;
  last_test?: TestRun;
  coverage?: FnCoverage[];
  bench_baseline?: Record<string, BenchResult>;
  dismissed?: Record<string, boolean>;
}

interface Preferences {
  default_test_level: string;
  default_scope: string;
  check_only_build: boolean;
  compact_cards: boolean;
}

interface ToolStatus {
  id: string;
  display_name: string;
  status: string;
  installed_version: string;
  recommended_version: string;
  upgrade_command: string;
  required: boolean;
}

interface ToolchainSummary {
  ok_count: number;
  total_count: number;
  missing_count: number;
  tools: ToolStatus[];
}

interface WorktreeInfo {
  kind: string;
  repo_name: string;
  branch: string;
  repo_root?: string;
}

interface JobStatus {
  id: string;
  workspace: string;
  kind: string;
  level: string;
  scope: string;
  status: 'running' | 'done' | 'failed' | 'cancelled';
  progress: string;
  logs?: string[];
  started_at: string;
  updated_at: string;
  snapshot?: SnapshotPayload;
  error?: string;
}

interface SnapshotSummary {
  truncated_items?: boolean;
  truncated_coverage?: boolean;
  total_items?: number;
  total_coverage?: number;
}

interface SnapshotPayload {
  workspace_dir: string;
  workspace_name: string;
  needs_workspace?: boolean;
  has_go_mod: boolean;
  worktree?: WorktreeInfo;
  initial_tab?: string;
  dirty_packages?: string[];
  state?: UIState;
  preferences?: Preferences;
  toolchain?: ToolchainSummary;
  active_job?: JobStatus;
  summary?: SnapshotSummary;
}

interface WaitBindPayload {
  bound?: boolean;
  snapshot?: SnapshotPayload;
}

interface SettingsPayload {
  toolchain: ToolchainSummary;
  config_loaded_from: string;
  workspace_dir: string;
  workspace_config_exists: boolean;
  workspace_config_path: string;
  preferences: Preferences;
}

interface StagedTarget {
  id: string;
  kind: string;
  file: string;
  line: number;
  label: string;
  detail: string;
}

const STAGE_STATUS_CLASSES = new Set(['ok', 'fail', 'warn', 'skipped', 'idle']);
const SEVERITY_CLASSES = new Set(['error', 'warn', 'info']);

const app = new App({ name: 'GoDoctor', version: '0.35.0' }, {});

let snapshot: SnapshotPayload | null = null;
let activeWorkspace = '';
let activeTab: 'gateboard' | 'coverage' | 'tests' = 'gateboard';
let activeScope: 'dirty' | 'all' = 'dirty';
let checkOnly = true;
let activeStageFilter = 'all';
let hideDismissed = true;
let covFilter: 'all' | 'low' | 'mutants' | 'dead' = 'all';
let expandedKey = '';
let focusIdx = 0;
let canMessage = false;
let canContext = false;
let bindConnecting = false;
let bindGeneration = 0;
let stateRevision = 0;
let activeTipTarget: HTMLElement | null = null;
let activeJob: JobStatus | null = null;
let jobNotice = '';
let jobCancelling = false;
let jobPollGeneration = 0;
let jobPollTimer: ReturnType<typeof setTimeout> | null = null;
let jobPollWake: (() => void) | null = null;
let pollingJobId = '';
let pollingWorkspace = '';
const staged = new Map<string, StagedTarget>();

const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;

function esc(s: unknown): string {
  return String(s ?? '')
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

function safeStageStatus(status: unknown): string {
  const v = String(status ?? '');
  return STAGE_STATUS_CLASSES.has(v) ? v : 'idle';
}

function safeSeverity(severity: unknown): string {
  const v = String(severity ?? '');
  return SEVERITY_CLASSES.has(v) ? v : 'info';
}

function isUnbound(): boolean {
  return !snapshot || !!snapshot.needs_workspace || !snapshot.workspace_dir;
}

function isHostError(res: unknown): boolean {
  return !!(res && typeof res === 'object' && 'isError' in res && (res as { isError?: boolean }).isError);
}

function extractHostError(res: unknown, fallback: string): string {
  if (res && typeof res === 'object' && 'content' in res) {
    const content = (res as { content?: Array<{ text?: string }> }).content;
    const txt = content?.[0]?.text;
    if (txt) return txt;
  }
  return fallback;
}

function updateRunControls(busy = !$('busy-banner').classList.contains('hidden')) {
  const btnBuild = $<HTMLButtonElement>('btn-run-build');
  const btnTest = $<HTMLButtonElement>('btn-run-test');
  const disabled = busy || isUnbound() || !snapshot?.has_go_mod || activeJob?.status === 'running';
  btnBuild.disabled = disabled;
  btnTest.disabled = disabled;
}

function setBusy(text: string) {
  const banner = $('busy-banner');
  if (text) {
    banner.textContent = text;
    banner.classList.remove('hidden');
    updateRunControls(true);
  } else {
    banner.classList.add('hidden');
    updateRunControls(false);
  }
}

function stopJobPolling() {
  jobPollGeneration++;
  pollingJobId = '';
  pollingWorkspace = '';
  if (jobPollTimer !== null) {
    clearTimeout(jobPollTimer);
    jobPollTimer = null;
  }
  if (jobPollWake) {
    const wake = jobPollWake;
    jobPollWake = null;
    wake();
  }
}

function waitPollDelay(ms: number): Promise<void> {
  return new Promise((resolve) => {
    jobPollWake = resolve;
    jobPollTimer = setTimeout(() => {
      jobPollTimer = null;
      jobPollWake = null;
      resolve();
    }, ms);
  });
}

function startJobPolling(ws: string, jobId: string) {
  if (pollingJobId === jobId && pollingWorkspace === ws) return;
  stopJobPolling();
  const gen = jobPollGeneration;
  pollingJobId = jobId;
  pollingWorkspace = ws;
  void pollJobLoop(ws, jobId, gen);
}

async function pollJobLoop(ws: string, jobId: string, gen: number) {
  while (gen === jobPollGeneration && activeWorkspace === ws) {
    await waitPollDelay(1500);
    if (gen !== jobPollGeneration || activeWorkspace !== ws) return;

    const job = await callAppTool<JobStatus>(
      'godoctor_ui_job_status',
      { workspace: ws, job_id: jobId },
      false
    );
    if (gen !== jobPollGeneration || activeWorkspace !== ws) return;

    if (!job) {
      stopJobPolling();
      activeJob = null;
      jobCancelling = false;
      renderJobPanel();
      updateRunControls();
      return;
    }

    if (job.status === 'running') {
      activeJob = job;
      renderJobPanel();
      updateRunControls();
      continue;
    }

    await handleTerminalJob(job, ws);
    return;
  }
}

async function handleTerminalJob(job: JobStatus, ws: string) {
  stopJobPolling();
  activeJob = null;
  jobCancelling = false;

  if (activeWorkspace !== ws) {
    renderJobPanel();
    updateRunControls();
    return;
  }

  if (job.status === 'done') {
    jobNotice = '';
    showError('');
    if (job.snapshot) {
      activeTab = 'tests';
      applySnapshot(job.snapshot, true);
    } else {
      const rev = stateRevision;
      const fresh = await callAppTool<SnapshotPayload>('godoctor_ui_snapshot', { workspace: ws });
      if (activeWorkspace !== ws) return;
      if (fresh && stateRevision === rev) {
        activeTab = 'tests';
        applySnapshot(fresh, true);
      } else {
        activeTab = 'tests';
        renderAll();
        updateRunControls();
      }
    }
    return;
  }

  if (job.status === 'failed') {
    jobNotice = '';
    renderJobPanel();
    updateRunControls();
    showError(job.error || 'Background test run failed.');
    return;
  }

  if (job.status === 'cancelled') {
    showError('');
    const label = job.level ? `${job.level} test run` : 'Background test run';
    jobNotice = `${label.charAt(0).toUpperCase() + label.slice(1)} cancelled.`;
    renderJobPanel();
    updateRunControls();
  }
}

async function cancelActiveJob() {
  if (!activeWorkspace || !activeJob || activeJob.status !== 'running' || jobCancelling) return;
  const ws = activeWorkspace;
  const jobId = activeJob.id;
  jobCancelling = true;
  renderJobPanel();

  const res = await callAppTool<JobStatus>('godoctor_ui_job_cancel', {
    workspace: ws,
    job_id: jobId,
  });

  if (activeWorkspace !== ws || activeJob?.id !== jobId) return;

  if (!res) {
    jobCancelling = false;
    renderJobPanel();
    return;
  }

  if (res.status === 'done' || res.status === 'failed' || res.status === 'cancelled') {
    await handleTerminalJob(res, ws);
  } else {
    activeJob = res;
    renderJobPanel();
  }
}

function showError(msg: string) {
  const banner = $('error-banner');
  if (!msg) {
    banner.classList.add('hidden');
    return;
  }
  $('error-text').textContent = msg;
  banner.classList.remove('hidden');
}

function hideTooltip() {
  activeTipTarget = null;
  $('gd-tooltip').classList.add('hidden');
}

function showTooltip(target: HTMLElement) {
  const text = target.dataset.tip || '';
  if (!text) {
    hideTooltip();
    return;
  }
  const dlg = $<HTMLDialogElement>('settings-dialog');
  if (dlg.open && !dlg.contains(target)) {
    hideTooltip();
    return;
  }
  activeTipTarget = target;
  const tipEl = $('gd-tooltip');
  tipEl.replaceChildren();

  const labelEl = document.createElement('span');
  labelEl.className = 'gd-tooltip-label';
  labelEl.textContent = text;
  tipEl.appendChild(labelEl);

  const kbd = target.dataset.kbd || '';
  if (kbd) {
    const kbdEl = document.createElement('kbd');
    kbdEl.textContent = kbd;
    tipEl.appendChild(kbdEl);
  }

  tipEl.classList.remove('hidden');

  const rect = target.getBoundingClientRect();
  const tipRect = tipEl.getBoundingClientRect();
  const preferTop = target.dataset.tipPos === 'top' || !!target.closest('#zone4');
  const gap = 6;
  const pad = 8;

  let top = preferTop ? rect.top - tipRect.height - gap : rect.bottom + gap;
  if (preferTop && top < pad) {
    top = rect.bottom + gap;
  } else if (!preferTop && top + tipRect.height > window.innerHeight - pad) {
    top = rect.top - tipRect.height - gap;
  }
  top = Math.max(pad, Math.min(top, window.innerHeight - tipRect.height - pad));

  let left = rect.left + (rect.width - tipRect.width) / 2;
  left = Math.max(pad, Math.min(left, window.innerWidth - tipRect.width - pad));

  tipEl.style.top = `${Math.round(top)}px`;
  tipEl.style.left = `${Math.round(left)}px`;
}

function wireTooltips() {
  document.addEventListener('pointerover', (e) => {
    const target = (e.target as HTMLElement | null)?.closest<HTMLElement>('[data-tip]');
    if (!target || !target.dataset.tip) return;
    if (target !== activeTipTarget) showTooltip(target);
  });

  document.addEventListener('pointerout', (e) => {
    if (!activeTipTarget) return;
    const related = e.relatedTarget as Node | null;
    if (related && activeTipTarget.contains(related)) return;
    hideTooltip();
  });

  document.addEventListener('focusin', (e) => {
    const target = (e.target as HTMLElement | null)?.closest<HTMLElement>('[data-tip]');
    if (target && target.dataset.tip) showTooltip(target);
  });

  document.addEventListener('focusout', () => hideTooltip());
  document.addEventListener('pointerdown', () => hideTooltip());
  window.addEventListener('scroll', () => hideTooltip(), true);
  window.addEventListener('resize', () => hideTooltip());
}

function applySnapshot(data: SnapshotPayload, preserveControls = false) {
  stateRevision++;
  const prevWs = activeWorkspace;
  snapshot = data;

  if (data.workspace_dir && !data.needs_workspace) {
    activeWorkspace = data.workspace_dir;
    bindConnecting = false;
    if (prevWs && prevWs !== activeWorkspace) {
      staged.clear();
      expandedKey = '';
      focusIdx = 0;
      stopJobPolling();
      activeJob = null;
      jobCancelling = false;
      jobNotice = '';
    }
  } else {
    activeWorkspace = '';
    stopJobPolling();
    activeJob = null;
    jobCancelling = false;
    jobNotice = '';
  }

  if (activeWorkspace && data.active_job?.status === 'running') {
    showError('');
    jobNotice = '';
    if (activeJob?.id !== data.active_job.id) {
      jobCancelling = false;
    }
    activeJob = data.active_job;
    startJobPolling(activeWorkspace, activeJob.id);
  } else if (data.active_job && activeJob && data.active_job.id === activeJob.id && data.active_job.status !== 'running') {
    stopJobPolling();
    activeJob = null;
    jobCancelling = false;
  }

  if (
    !preserveControls &&
    (data.initial_tab === 'gateboard' || data.initial_tab === 'coverage' || data.initial_tab === 'tests')
  ) {
    activeTab = data.initial_tab;
  }
  if (!preserveControls && data.preferences) {
    activeScope = data.preferences.default_scope === 'all' ? 'all' : 'dirty';
    checkOnly = data.preferences.check_only_build;
    $<HTMLSelectElement>('select-test-level').value = data.preferences.default_test_level || 'basic';
  }
  setBusy('');
  renderAll();
}

async function hydrateSnapshot(ws: string) {
  const rev = stateRevision;
  const full = await callAppTool<SnapshotPayload>('godoctor_ui_snapshot', { workspace: ws });
  if (!full) return;
  if (stateRevision !== rev || activeWorkspace !== ws) return;
  applySnapshot(full, true);
}

async function connectWorkspace() {
  if (!canMessage || bindConnecting) return;

  const gen = ++bindGeneration;
  bindConnecting = true;
  showError('');
  renderZone3();

  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  const token = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');

  const text = [
    `[GoDoctor · Connect Workspace]`,
    `Open this conversation's active workspace in GoDoctor by calling open_godoctor with the active workspace path and bind_token "${token}".`,
  ].join('\n');

  try {
    const res = await app.sendMessage({
      role: 'user',
      content: [{ type: 'text', text }],
    });
    if (isHostError(res)) {
      if (gen === bindGeneration) {
        bindConnecting = false;
        renderZone3();
        showError(extractHostError(res, 'Could not request workspace from chat. Retry or open GoDoctor from chat.'));
      }
      return;
    }
  } catch (err) {
    if (gen === bindGeneration) {
      bindConnecting = false;
      renderZone3();
      showError(`Could not request workspace from chat: ${String(err)}`);
    }
    return;
  }

  for (let burst = 0; burst < 5; burst++) {
    if (gen !== bindGeneration || activeWorkspace) return;
    const res = await callAppTool<WaitBindPayload>('godoctor_ui_wait_bind', {
      bind_token: token,
      timeout_ms: 12000,
    });
    if (gen !== bindGeneration || activeWorkspace) return;
    if (!res) {
      bindConnecting = false;
      renderZone3();
      return;
    }
    if (res.bound && res.snapshot?.workspace_dir) {
      ++bindGeneration;
      bindConnecting = false;
      applySnapshot(res.snapshot);
      if (
        res.snapshot.has_go_mod &&
        (res.snapshot.summary?.truncated_items || res.snapshot.summary?.truncated_coverage)
      ) {
        void hydrateSnapshot(res.snapshot.workspace_dir);
      }
      return;
    }
  }

  if (gen === bindGeneration && !activeWorkspace) {
    bindConnecting = false;
    renderZone3();
    showError('Agent did not respond in time. Retry or open GoDoctor from chat.');
  }
}

function renderAll() {
  hideTooltip();
  const unbound = isUnbound();
  const hasMod = !unbound && !!snapshot?.has_go_mod;

  // Zone 1: bare target name + linked-worktree cue
  $('workspace-pill').textContent = unbound ? 'Connect Workspace' : (snapshot?.workspace_name || 'workspace');

  const wtCue = $('worktree-cue');
  const wt = !unbound ? snapshot?.worktree : undefined;
  if (wt?.kind === 'linked') {
    const repo = wt.repo_name || snapshot?.workspace_name || '';
    const tip = wt.branch ? `${repo} · ${wt.branch}` : repo;
    wtCue.dataset.tip = tip;
    wtCue.setAttribute('aria-label', `Linked worktree: ${tip}`);
    wtCue.classList.remove('hidden');
  } else {
    wtCue.dataset.tip = '';
    wtCue.classList.add('hidden');
  }

  // Zone 1 Tabs
  $('zone1-tabs').classList.toggle('hidden', !hasMod);
  document.querySelectorAll<HTMLButtonElement>('.gd-tab').forEach((btn) => {
    btn.setAttribute('aria-selected', String(btn.dataset.tab === activeTab));
  });

  // Zone 2: collapse cleanly when unbound or missing go.mod / go.work
  $('zone2').classList.toggle('hidden', !hasMod);
  if (hasMod) {
    const dirtyCnt = snapshot?.dirty_packages?.length || 0;
    $('scope-dirty').textContent = dirtyCnt > 0 ? `Dirty (${dirtyCnt})` : 'Dirty';
    $('scope-dirty').classList.toggle('active', activeScope === 'dirty');
    $('scope-all').classList.toggle('active', activeScope === 'all');

    const chkBtn = $('toggle-check-only');
    chkBtn.textContent = checkOnly ? 'Check' : 'Auto-Fix';
    chkBtn.classList.toggle('autofix', !checkOnly);

    renderZone2Filters();
  }

  renderZone3();
  renderZone4();
}

function renderZone2Filters() {
  const host = $('zone2-filters');
  if (activeTab === 'gateboard') {
    host.classList.remove('hidden');
    host.innerHTML = `
      <button class="gd-filter-chip ${activeStageFilter === 'all' ? 'active' : ''}" data-filter="stage:all" type="button">All stages</button>
      <button class="gd-filter-chip ${hideDismissed ? 'active' : ''}" data-filter="toggle:dismissed" type="button">${hideDismissed ? 'Hiding dismissed' : 'Showing dismissed'}</button>
    `;
  } else if (activeTab === 'coverage') {
    host.classList.remove('hidden');
    host.innerHTML = `
      <button class="gd-filter-chip ${covFilter === 'all' ? 'active' : ''}" data-filter="cov:all" type="button">All</button>
      <button class="gd-filter-chip ${covFilter === 'low' ? 'active' : ''}" data-filter="cov:low" type="button">&lt; 80%</button>
      <button class="gd-filter-chip ${covFilter === 'mutants' ? 'active' : ''}" data-filter="cov:mutants" type="button">Mutants</button>
      <button class="gd-filter-chip ${covFilter === 'dead' ? 'active' : ''}" data-filter="cov:dead" type="button">Deadcode</button>
    `;
  } else {
    host.classList.add('hidden');
    host.innerHTML = '';
  }
}

function renderJobPanel() {
  const slot = $('job-slot');
  if (isUnbound() || !snapshot?.has_go_mod) {
    slot.classList.add('hidden');
    slot.innerHTML = '';
    return;
  }

  if (activeJob && activeJob.status === 'running') {
    const prevLogs = document.getElementById('job-logs');
    const wasNearBottom = !prevLogs || prevLogs.scrollHeight - prevLogs.scrollTop - prevLogs.clientHeight < 20;
    const prevScrollTop = prevLogs ? prevLogs.scrollTop : 0;

    const title = [activeJob.level || activeJob.kind, activeJob.scope].filter(Boolean).join(' · ').toUpperCase();
    const logs = activeJob.logs || [];
    const logsHtml =
      logs.length > 0
        ? `<pre id="job-logs" class="gd-job-logs">${logs.map((line) => esc(line)).join('\n')}</pre>`
        : '';

    slot.innerHTML = `
      <article class="gd-card gd-job-card">
        <div class="gd-card-head">
          <div class="gd-action-group">
            <span class="gd-badge warn">RUNNING</span>
            <strong>${esc(title || 'BACKGROUND JOB')}</strong>
          </div>
          <button id="btn-cancel-job" class="gd-btn gd-btn-danger" type="button" ${jobCancelling ? 'disabled' : ''}>
            ${jobCancelling ? 'Cancelling...' : 'Cancel'}
          </button>
        </div>
        <div class="gd-card-msg">${esc(activeJob.progress || 'Running background test suite...')}</div>
        ${logsHtml}
      </article>`;
    slot.classList.remove('hidden');

    const nextLogs = document.getElementById('job-logs');
    if (nextLogs) {
      nextLogs.scrollTop = wasNearBottom ? nextLogs.scrollHeight : prevScrollTop;
    }
    return;
  }

  if (jobNotice) {
    slot.innerHTML = `
      <div class="gd-notice-banner" role="status">
        <span>${esc(jobNotice)}</span>
        <button id="btn-dismiss-notice" class="gd-link-btn" type="button">Dismiss</button>
      </div>`;
    slot.classList.remove('hidden');
    return;
  }

  slot.classList.add('hidden');
  slot.innerHTML = '';
}

function renderZone3() {
  renderJobPanel();
  const content = $('zone3-content');
  if (isUnbound()) {
    renderUnboundCard(content);
    return;
  }
  if (!snapshot?.has_go_mod) {
    content.innerHTML = `
      <article class="gd-card gd-unbound-card">
        <strong>No Go module found</strong>
        <div class="gd-card-msg">No go.mod or go.work found in this workspace. Open a Go project from chat to run GoDoctor checks.</div>
      </article>`;
    return;
  }
  const compact = snapshot?.preferences?.compact_cards ? 'compact' : '';
  if (activeTab === 'gateboard') {
    renderGateboard(content, compact);
  } else if (activeTab === 'coverage') {
    renderCoverage(content, compact);
  } else {
    renderTests(content, compact);
  }
}

function renderUnboundCard(container: HTMLElement) {
  if (canMessage) {
    container.innerHTML = `
      <article class="gd-card gd-unbound-card">
        <strong>Connect Workspace</strong>
        <div class="gd-card-msg">Bind GoDoctor to this conversation's active Go workspace to run builds, tests, and coverage checks.</div>
        <button id="btn-connect-workspace" class="gd-btn gd-btn-primary" type="button" ${bindConnecting ? 'disabled' : ''}>
          ${bindConnecting ? 'Connecting...' : 'Connect Workspace'}
        </button>
      </article>`;
  } else {
    container.innerHTML = `
      <article class="gd-card gd-unbound-card">
        <strong>Connect Workspace</strong>
        <div class="gd-card-msg">Open your Go project in GoDoctor through chat to start inspecting builds, tests, and coverage.</div>
      </article>`;
  }
}

function renderGateboard(container: HTMLElement, compact: string) {
  const build = snapshot?.state?.last_build;
  if (!build) {
    container.innerHTML = `
      <div class="gd-empty">
        <strong>Gateboard ready</strong><br/>
        Click <b>Build</b> above to run build, test, and lint checks.
      </div>`;
    return;
  }

  const rail = (build.stages || [])
    .map(
      (s) => `
      <button class="gd-stage-pill ${safeStageStatus(s.status)} ${activeStageFilter === s.stage ? 'active' : ''}" data-stage-pick="${esc(s.stage)}" type="button">
        <strong>${esc(s.stage)}</strong>
        <span>${s.findings > 0 ? s.findings : esc(s.status)}</span>
      </button>`
    )
    .join('');

  const items = (build.items || []).filter((it) => {
    if (hideDismissed && it.dismissed) return false;
    if (activeStageFilter !== 'all' && it.stage !== activeStageFilter) return false;
    return true;
  });

  if (items.length === 0) {
    container.innerHTML = `
      <div class="gd-stage-rail">${rail}</div>
      <div class="gd-empty">No findings match the current filter.</div>`;
    return;
  }

  if (focusIdx >= items.length) focusIdx = items.length - 1;
  if (focusIdx < 0) focusIdx = 0;

  const cards = items
    .map((it, idx) => {
      const isStaged = staged.has(it.fingerprint);
      const loc = it.file ? `${it.file}${it.line ? ':' + it.line : ''}` : it.package;
      return `
        <article class="gd-card ${compact} ${idx === focusIdx ? 'focused' : ''} ${it.dismissed ? 'dismissed' : ''}">
          <div class="gd-card-head">
            <span class="gd-card-title" data-tip="${esc(loc)}">${esc(loc)}</span>
            <span class="gd-badge ${safeSeverity(it.severity)}">${esc(it.stage)}</span>
          </div>
          <div class="gd-card-msg">${esc(it.message)}</div>
          <div class="gd-card-actions">
            <label><input type="checkbox" data-stage-item="${esc(it.fingerprint)}" ${isStaged ? 'checked' : ''}/> Stage</label>
            ${it.file ? `<button class="gd-link-btn" data-open-file="${esc(it.file)}" type="button">Open File</button>` : ''}
            <button class="gd-link-btn" data-dismiss="${esc(it.fingerprint)}" data-dismiss-action="${it.dismissed ? 'restore' : 'dismiss'}" type="button">
              ${it.dismissed ? 'Restore' : 'Dismiss'}
            </button>
          </div>
        </article>`;
    })
    .join('');

  container.innerHTML = `<div class="gd-stage-rail">${rail}</div>${cards}`;
}

function renderCoverage(container: HTMLElement, compact: string) {
  const list = (snapshot?.state?.coverage || []).filter((fn) => {
    if (covFilter === 'low') return fn.coverage_pct < 80;
    if (covFilter === 'mutants') return (fn.mutants_alive || 0) > 0;
    if (covFilter === 'dead') return !!fn.dead;
    return true;
  });

  if (list.length === 0) {
    container.innerHTML = `
      <div class="gd-empty">
        <strong>No coverage data yet</strong><br/>
        Run <b>Test (basic)</b> or <b>Build</b> to inspect function coverage.
      </div>`;
    return;
  }

  const cardsHtml = list
    .slice(0, 120)
    .map((fn) => {
      const key = `${fn.file}:${fn.start_line}:${fn.func}`;
      const rawPct = Number.isFinite(fn.coverage_pct) ? fn.coverage_pct : 0;
      const clampedPct = Math.max(0, Math.min(100, rawPct));
      const pct = clampedPct.toFixed(0);
      const barCls = clampedPct < 50 ? 'low' : clampedPct < 80 ? 'mid' : '';
      const isExpanded = expandedKey === key;
      const isStaged = staged.has(key);
      const spans = (fn.uncovered_spans || [])
        .map((sp) => `L${sp.start_line}-${sp.end_line} (${sp.stmts} stmts)`)
        .join(', ');
      const mutBadge = fn.mutants_alive
        ? `<span class="gd-badge warn">${fn.mutants_alive} ${fn.mutants_alive === 1 ? 'mutant' : 'mutants'}</span>`
        : '';
      return `
        <article class="gd-card ${compact}">
          <div class="gd-card-head">
            <span class="gd-card-title" data-tip="${esc(fn.file)}:${fn.start_line}">${esc(fn.func)}</span>
            <div class="gd-action-group">
              ${mutBadge}
              ${fn.dead ? `<span class="gd-badge error">dead</span>` : ''}
              <span class="gd-badge ${clampedPct >= 80 ? 'ok' : clampedPct >= 50 ? 'warn' : 'error'}">${pct}%</span>
            </div>
          </div>
          <div class="gd-bar-track"><div class="gd-bar-fill ${barCls}" style="width:${pct}%"></div></div>
          <div class="gd-card-actions">
            <span class="gd-staged-summary">${esc(fn.file)}:${fn.start_line} (${fn.covered}/${fn.stmts})</span>
            <button class="gd-link-btn" data-expand="${esc(key)}" type="button">${isExpanded ? 'Hide' : 'Spans'}</button>
            <button class="gd-link-btn" data-open-file="${esc(fn.file)}" type="button">Open</button>
            <label><input type="checkbox" data-stage-cov="${esc(key)}" ${isStaged ? 'checked' : ''}/> Stage</label>
          </div>
          ${isExpanded ? `<div class="gd-drawer">${spans ? 'Uncovered: ' + esc(spans) : 'All statements covered.'}</div>` : ''}
        </article>`;
    })
    .join('');

  const truncHtml =
    list.length > 120
      ? `<div class="gd-card compact gd-trunc-notice"><div class="gd-card-msg">Showing first 120 of ${list.length} functions. Use filters above to narrow.</div></div>`
      : '';

  container.innerHTML = cardsHtml + truncHtml;
}

function renderTests(container: HTMLElement, compact: string) {
  const run = snapshot?.state?.last_test;
  if (!run) {
    container.innerHTML = `
      <div class="gd-empty">
        <strong>No test run yet</strong><br/>
        Choose a level (<code>fast</code>, <code>basic</code>, <code>benchmark</code>, or <code>complete</code>) and click <b>Test</b>.
      </div>`;
    return;
  }

  let html = `
    <div class="gd-card ${compact}">
      <div class="gd-card-head">
        <strong>${esc(run.level.toUpperCase())} · ${esc(run.scope)}</strong>
        <span class="gd-badge ${run.failed > 0 ? 'error' : 'ok'}">${run.passed} pass · ${run.failed} fail · ${run.skipped} skip</span>
      </div>
      ${run.note ? `<div class="gd-card-msg">${esc(run.note)}</div>` : ''}
    </div>`;

  if (run.failures && run.failures.length > 0) {
    html += run.failures
      .map((f) => {
        const key = `fail:${f.package}:${f.test}`;
        const isStaged = staged.has(key);
        return `
          <article class="gd-card ${compact}">
            <div class="gd-card-head">
              <span class="gd-card-title">${esc(f.test)}</span>
              <span class="gd-badge error">FAIL</span>
            </div>
            <div class="gd-drawer">${esc(f.output || 'Test failed')}</div>
            <div class="gd-card-actions">
              <label><input type="checkbox" data-stage-fail="${esc(key)}" ${isStaged ? 'checked' : ''}/> Stage failure</label>
            </div>
          </article>`;
      })
      .join('');
  }

  if (run.benchmarks && run.benchmarks.length > 0) {
    const hasBase = snapshot?.state?.bench_baseline && Object.keys(snapshot.state.bench_baseline).length > 0;
    html += `
      <div class="gd-card ${compact}">
        <div class="gd-card-head">
          <strong>Benchmarks</strong>
          <div class="gd-action-group">
            <button class="gd-link-btn" data-triage-action="pin_bench_baseline" type="button">Pin Baseline</button>
            ${hasBase ? `<button class="gd-link-btn" data-triage-action="clear_bench_baseline" type="button">Clear</button>` : ''}
          </div>
        </div>
        ${run.benchmarks
          .map((b) => {
            const delta =
              b.delta_ns_pct !== undefined
                ? `<span class="gd-badge ${b.delta_ns_pct > 5 ? 'error' : b.delta_ns_pct < -5 ? 'ok' : 'info'}">${b.delta_ns_pct > 0 ? '+' : ''}${b.delta_ns_pct.toFixed(1)}%</span>`
                : '';
            return `
              <div class="gd-tool-row">
                <span class="gd-card-title" data-tip="${esc(b.name)}">${esc(b.name)}</span>
                <span>${b.ns_per_op.toFixed(1)} ns/op · ${b.allocs_per_op.toFixed(0)} allocs ${delta}</span>
              </div>`;
          })
          .join('')}
      </div>`;
  }

  if (run.mutants && run.mutants.length > 0) {
    html += run.mutants
      .map((m) => {
        const isStaged = staged.has(m.fingerprint);
        return `
          <article class="gd-card ${compact}">
            <div class="gd-card-head">
              <span class="gd-card-title">${esc(m.file)}:${m.line}</span>
              <span class="gd-badge warn">MUTANT</span>
            </div>
            <div class="gd-card-msg">${esc(m.message)}</div>
            <div class="gd-card-actions">
              <label><input type="checkbox" data-stage-mutant="${esc(m.fingerprint)}" ${isStaged ? 'checked' : ''}/> Stage</label>
              <button class="gd-link-btn" data-open-file="${esc(m.file)}" type="button">Open File</button>
            </div>
          </article>`;
      })
      .join('');
  }

  container.innerHTML = html;
}

function renderZone4() {
  const dock = $('zone4');
  if ((!canMessage && !canContext) || isUnbound() || !snapshot?.has_go_mod) {
    dock.classList.add('hidden');
    return;
  }
  dock.classList.remove('hidden');
  const count = staged.size;
  $('staged-summary').textContent =
    count > 0 ? `${count} item${count === 1 ? '' : 's'} staged for agent` : 'Select items above to stage for agent';
  const btnAttach = $<HTMLButtonElement>('btn-attach');
  const btnSend = $<HTMLButtonElement>('btn-send');
  btnAttach.classList.toggle('hidden', !canContext);
  btnSend.classList.toggle('hidden', !canMessage);
  btnAttach.disabled = count === 0;
  btnSend.disabled = count === 0;
}

function buildEnvelopeFields() {
  const items = Array.from(staged.values());
  const ws = (activeWorkspace || snapshot?.workspace_dir || '').replace(/\/+$/, '');
  const firstFile = items.find((i) => i.file)?.file || '';
  const absFile = firstFile ? `${ws}/${firstFile}` : ws;
  const wt = snapshot?.worktree;
  const worktreeLine = wt?.kind === 'linked' && wt.branch ? `Worktree: ${wt.branch} (linked)` : '';
  const targets = items.map((i) => `${i.kind}: ${i.label}`).join(', ');
  const contextLines = items
    .map((i, idx) => `${idx + 1}. [${i.kind}] ${i.file ? i.file + (i.line ? ':' + i.line : '') + ' - ' : ''}${i.detail}`)
    .join('\n');
  return { absFile, worktreeLine, targets, contextLines };
}

function buildAttachedContext(): string {
  const { absFile, worktreeLine, targets, contextLines } = buildEnvelopeFields();
  const lines = [
    `[GoDoctor · Staged Context]`,
    `File: ${absFile}`,
  ];
  if (worktreeLine) lines.push(worktreeLine);
  lines.push(`Target: ${targets}`);
  lines.push(`Context:\n${contextLines}`);
  return lines.join('\n');
}

function buildSendEnvelope(): string {
  const { absFile, worktreeLine, targets, contextLines } = buildEnvelopeFields();
  const lines = [
    `[GoDoctor · Triage Action]`,
    `Address the selected GoDoctor findings below.`,
    `File: ${absFile}`,
  ];
  if (worktreeLine) lines.push(worktreeLine);
  lines.push(`Target: ${targets}`);
  lines.push(`Context:\n${contextLines}`);
  return lines.join('\n');
}

async function handleAttach() {
  if (!canContext || staged.size === 0) return;
  const text = buildAttachedContext();
  try {
    const res = await app.updateModelContext({
      content: [{ type: 'text', text }],
    });
    if (isHostError(res)) {
      showError(extractHostError(res, 'Could not attach context to chat.'));
      return;
    }
    showError('');
    const count = staged.size;
    $('attached-text').textContent = `Attached ${count} item${count === 1 ? '' : 's'} to next message`;
    $('attached-banner').classList.remove('hidden');
  } catch (err) {
    showError(`Could not attach context: ${String(err)}`);
  }
}

async function handleClearAttached() {
  if (!canContext) return;
  try {
    const res = await app.updateModelContext({ content: [] });
    if (isHostError(res)) {
      showError(extractHostError(res, 'Could not clear attached context.'));
      return;
    }
    showError('');
    $('attached-banner').classList.add('hidden');
  } catch (err) {
    showError(`Could not clear attached context: ${String(err)}`);
  }
}

async function handleSend() {
  if (!canMessage || staged.size === 0) return;
  const text = buildSendEnvelope();
  try {
    const res = await app.sendMessage({
      role: 'user',
      content: [{ type: 'text', text }],
    });
    if (isHostError(res)) {
      showError(extractHostError(res, 'Could not send message to chat.'));
      return;
    }
    showError('');
    staged.clear();
    renderAll();
  } catch (err) {
    showError(`Could not send message: ${String(err)}`);
  }
}

async function openWorkspaceFile(relFile: string) {
  const ws = activeWorkspace || snapshot?.workspace_dir || '';
  if (!ws || !relFile) return;

  const normalized = relFile.replaceAll('\\', '/').trim();
  if (!normalized) return;
  if (normalized.startsWith('/') || /^[a-zA-Z]:/.test(normalized)) {
    showError('Refused to open path outside the active workspace.');
    return;
  }

  const segments = normalized.split('/');
  const cleanSegments: string[] = [];
  for (const seg of segments) {
    if (!seg || seg === '.') continue;
    if (seg === '..') {
      showError('Refused to open path outside the active workspace.');
      return;
    }
    cleanSegments.push(seg);
  }
  if (cleanSegments.length === 0) return;

  const base = ws.replaceAll('\\', '/').replace(/\/+$/, '');
  const joined = `${base}/${cleanSegments.join('/')}`;
  const uri = encodeURI(joined.startsWith('/') ? `file://${joined}` : `file:///${joined}`);

  try {
    await app.request(
      {
        method: 'com.google.antigravity/toggle-aux-pane',
        params: { tabType: 'fileView', uri },
      },
      z.object({ isError: z.boolean().optional() }).passthrough()
    );
  } catch {
    // Host does not support toggle-aux-pane on this surface
  }
}

async function callAppTool<T>(
  name: string,
  args: Record<string, unknown>,
  clearError = true
): Promise<T | null> {
  try {
    const res = await app.callServerTool({ name, arguments: args });
    if (res.isError) {
      const txt = (res.content?.[0] as { text?: string } | undefined)?.text || 'Tool error';
      showError(txt);
      return null;
    }
    if (clearError) showError('');
    return (res.structuredContent as T) || null;
  } catch (err) {
    showError(String(err));
    return null;
  }
}

function toggleStage(id: string, checked: boolean, target: StagedTarget | null) {
  if (checked && target) {
    staged.set(id, target);
  } else {
    staged.delete(id);
  }
  renderZone4();
}

async function openSettings() {
  hideTooltip();
  const dlg = $<HTMLDialogElement>('settings-dialog');
  $('settings-body').textContent = 'Loading settings...';
  dlg.showModal();
  const data = await callAppTool<SettingsPayload>('godoctor_ui_settings', {
    workspace: activeWorkspace,
    action: 'get',
  });
  if (!data) {
    $('settings-body').textContent = 'Could not load settings.';
    return;
  }
  renderSettingsBody(data);
}

function renderSettingsBody(data: SettingsPayload) {
  const toolsHtml = (data.toolchain?.tools || [])
    .map(
      (t) => `
      <div class="gd-tool-row">
        <div>
          <strong>${esc(t.display_name)}</strong>
          <div class="gd-staged-summary">${esc(t.installed_version || 'not installed')}</div>
        </div>
        <span class="gd-badge ${t.status === 'OK' ? 'ok' : t.status === 'MISSING' ? 'error' : 'warn'}">${esc(t.status)}</span>
      </div>`
    )
    .join('');

  const workspaceConfigHtml = data.workspace_dir
    ? `
      <section>
        <h3 class="gd-section-title">Workspace Config</h3>
        <div class="gd-section-sub gd-mono-path">${esc(data.workspace_config_path)}</div>
        <div class="gd-pref-row">
          <span>${data.workspace_config_exists ? 'Active workspace config' : 'Using default settings'}</span>
          ${!data.workspace_config_exists ? `<button id="btn-init-cfg" class="gd-btn" type="button">Create .godoctor.yaml</button>` : ''}
        </div>
      </section>`
    : '';

  const prefs = data.preferences || {
    default_test_level: 'basic',
    default_scope: 'dirty',
    check_only_build: true,
    compact_cards: false,
  };

  $('settings-body').innerHTML = `
    <section>
      <h3 class="gd-section-title">Toolchain</h3>
      <div class="gd-section-sub">Checks Go tools installed on PATH</div>
      ${toolsHtml}
    </section>
    ${workspaceConfigHtml}
    <section>
      <h3 class="gd-section-title">Preferences</h3>
      <div class="gd-section-sub">Saved to preferences.json</div>
      <div class="gd-pref-row">
        <label for="pref-level">Default test level</label>
        <select id="pref-level" class="gd-select">
          <option value="fast" ${prefs.default_test_level === 'fast' ? 'selected' : ''}>fast</option>
          <option value="basic" ${prefs.default_test_level === 'basic' ? 'selected' : ''}>basic</option>
          <option value="benchmark" ${prefs.default_test_level === 'benchmark' ? 'selected' : ''}>benchmark</option>
          <option value="complete" ${prefs.default_test_level === 'complete' ? 'selected' : ''}>complete</option>
        </select>
      </div>
      <div class="gd-pref-row">
        <label for="pref-scope">Default package scope</label>
        <select id="pref-scope" class="gd-select">
          <option value="dirty" ${prefs.default_scope !== 'all' ? 'selected' : ''}>dirty</option>
          <option value="all" ${prefs.default_scope === 'all' ? 'selected' : ''}>all</option>
        </select>
      </div>
      <div class="gd-pref-row">
        <label for="pref-build-mode">Default build mode</label>
        <select id="pref-build-mode" class="gd-select">
          <option value="check" ${prefs.check_only_build ? 'selected' : ''}>Check only</option>
          <option value="autofix" ${!prefs.check_only_build ? 'selected' : ''}>Auto-fix</option>
        </select>
      </div>
      <div class="gd-pref-row">
        <label for="pref-compact">Compact cards</label>
        <input id="pref-compact" type="checkbox" ${prefs.compact_cards ? 'checked' : ''} />
      </div>
      <button id="btn-save-prefs" class="gd-btn gd-btn-primary" type="button">Save Preferences</button>
    </section>`;

  $('btn-init-cfg')?.addEventListener('click', async () => {
    const updated = await callAppTool<SettingsPayload>('godoctor_ui_settings', {
      workspace: activeWorkspace || data.workspace_dir,
      action: 'init_config',
    });
    if (updated) renderSettingsBody(updated);
  });

  $('btn-save-prefs')?.addEventListener('click', async () => {
    const nextPrefs: Preferences = {
      default_test_level: $<HTMLSelectElement>('pref-level').value,
      default_scope: $<HTMLSelectElement>('pref-scope').value === 'all' ? 'all' : 'dirty',
      check_only_build: $<HTMLSelectElement>('pref-build-mode').value !== 'autofix',
      compact_cards: $<HTMLInputElement>('pref-compact').checked,
    };
    const updated = await callAppTool<SettingsPayload>('godoctor_ui_settings', {
      workspace: activeWorkspace || data.workspace_dir,
      action: 'save_prefs',
      preferences: nextPrefs,
    });
    if (updated) {
      activeScope = updated.preferences.default_scope === 'all' ? 'all' : 'dirty';
      checkOnly = updated.preferences.check_only_build;
      $<HTMLSelectElement>('select-test-level').value = updated.preferences.default_test_level || 'basic';
      if (snapshot) {
        snapshot.preferences = updated.preferences;
      }
      renderSettingsBody(updated);
      renderAll();
    }
  });
}

function wireEvents() {
  wireTooltips();

  // Tabs
  document.querySelectorAll<HTMLButtonElement>('.gd-tab').forEach((btn) => {
    btn.addEventListener('click', () => {
      activeTab = btn.dataset.tab as 'gateboard' | 'coverage' | 'tests';
      focusIdx = 0;
      renderAll();
    });
  });

  // Scope & CheckOnly
  $('scope-dirty').addEventListener('click', () => { activeScope = 'dirty'; renderAll(); });
  $('scope-all').addEventListener('click', () => { activeScope = 'all'; renderAll(); });
  $('toggle-check-only').addEventListener('click', () => { checkOnly = !checkOnly; renderAll(); });
  $('btn-dismiss-error').addEventListener('click', () => showError(''));

  // Manual Build trigger
  $('btn-run-build').addEventListener('click', async () => {
    if (!activeWorkspace || activeJob?.status === 'running') return;
    stateRevision++;
    jobNotice = '';
    setBusy(`Running Gateboard (${checkOnly ? 'check-only' : 'auto-fix'}, ${activeScope})...`);
    try {
      const next = await callAppTool<SnapshotPayload>('godoctor_ui_run_build', {
        workspace: activeWorkspace,
        scope: activeScope,
        check_only: checkOnly,
      });
      if (next) {
        activeTab = 'gateboard';
        applySnapshot(next, true);
      }
    } finally {
      setBusy('');
    }
  });

  // Manual Test trigger with level control
  $('btn-run-test').addEventListener('click', async () => {
    if (!activeWorkspace || activeJob?.status === 'running') return;
    const level = $<HTMLSelectElement>('select-test-level').value;
    stateRevision++;
    jobNotice = '';
    setBusy(`Running tests (${level}, ${activeScope})...`);
    try {
      const next = await callAppTool<SnapshotPayload>('godoctor_ui_run_test', {
        workspace: activeWorkspace,
        level,
        scope: activeScope,
      });
      if (next) {
        activeTab = 'tests';
        applySnapshot(next, true);
      }
    } finally {
      setBusy('');
    }
  });

  // Zone 2 filters
  $('zone2-filters').addEventListener('click', (e) => {
    const btn = (e.target as HTMLElement).closest<HTMLElement>('[data-filter]');
    if (!btn) return;
    const [kind, val] = (btn.dataset.filter || '').split(':');
    if (kind === 'stage') activeStageFilter = val;
    if (kind === 'toggle' && val === 'dismissed') hideDismissed = !hideDismissed;
    if (kind === 'cov') covFilter = val as typeof covFilter;
    renderAll();
  });

  // Zone 3 delegation
  $('zone3').addEventListener('click', async (e) => {
    const el = e.target as HTMLElement;
    if (el.closest('#btn-connect-workspace')) {
      await connectWorkspace();
      return;
    }
    if (el.closest('#btn-cancel-job')) {
      await cancelActiveJob();
      return;
    }
    if (el.closest('#btn-dismiss-notice')) {
      jobNotice = '';
      renderJobPanel();
      return;
    }
    const stageBtn = el.closest<HTMLElement>('[data-stage-pick]');
    if (stageBtn) {
      const st = stageBtn.dataset.stagePick || 'all';
      activeStageFilter = activeStageFilter === st ? 'all' : st;
      renderAll();
      return;
    }
    const openBtn = el.closest<HTMLElement>('[data-open-file]');
    if (openBtn) {
      await openWorkspaceFile(openBtn.dataset.openFile || '');
      return;
    }
    const expBtn = el.closest<HTMLElement>('[data-expand]');
    if (expBtn) {
      const k = expBtn.dataset.expand || '';
      expandedKey = expandedKey === k ? '' : k;
      renderZone3();
      return;
    }
    const dismissBtn = el.closest<HTMLElement>('[data-dismiss]');
    if (dismissBtn) {
      if (!activeWorkspace) return;
      const next = await callAppTool<SnapshotPayload>('godoctor_ui_triage_update', {
        workspace: activeWorkspace,
        action: dismissBtn.dataset.dismissAction || 'dismiss',
        fingerprint: dismissBtn.dataset.dismiss || '',
      });
      if (next) applySnapshot(next, true);
      return;
    }
    const triageBtn = el.closest<HTMLElement>('[data-triage-action]');
    if (triageBtn) {
      if (!activeWorkspace) return;
      const next = await callAppTool<SnapshotPayload>('godoctor_ui_triage_update', {
        workspace: activeWorkspace,
        action: triageBtn.dataset.triageAction || '',
      });
      if (next) applySnapshot(next, true);
    }
  });

  $('zone3').addEventListener('change', (e) => {
    const input = e.target as HTMLInputElement;
    if (input.dataset.stageItem) {
      const fp = input.dataset.stageItem;
      const item = snapshot?.state?.last_build?.items?.find((i) => i.fingerprint === fp);
      toggleStage(
        fp,
        input.checked,
        item
          ? { id: fp, kind: item.stage, file: item.file, line: item.line, label: item.symbol || item.file, detail: item.message }
          : null
      );
    } else if (input.dataset.stageCov) {
      const key = input.dataset.stageCov;
      const fn = snapshot?.state?.coverage?.find((f) => `${f.file}:${f.start_line}:${f.func}` === key);
      const clampedPct = fn ? Math.max(0, Math.min(100, Number.isFinite(fn.coverage_pct) ? fn.coverage_pct : 0)) : 0;
      toggleStage(
        key,
        input.checked,
        fn
          ? {
              id: key,
              kind: 'coverage',
              file: fn.file,
              line: fn.start_line,
              label: fn.func,
              detail: `${clampedPct.toFixed(0)}% coverage (${fn.covered}/${fn.stmts} stmts)`,
            }
          : null
      );
    } else if (input.dataset.stageFail) {
      const key = input.dataset.stageFail;
      const fl = snapshot?.state?.last_test?.failures?.find((f) => `fail:${f.package}:${f.test}` === key);
      toggleStage(
        key,
        input.checked,
        fl ? { id: key, kind: 'test', file: '', line: 0, label: fl.test, detail: `${fl.package} ${fl.test} failed` } : null
      );
    } else if (input.dataset.stageMutant) {
      const fp = input.dataset.stageMutant;
      const m = snapshot?.state?.last_test?.mutants?.find((i) => i.fingerprint === fp);
      toggleStage(
        fp,
        input.checked,
        m ? { id: fp, kind: 'mutant', file: m.file, line: m.line, label: m.symbol || m.file, detail: m.message } : null
      );
    }
  });

  // Zone 4 Agent Dock: strictly separate Attach vs Send
  $('btn-attach').addEventListener('click', () => { void handleAttach(); });
  $('btn-clear-attached').addEventListener('click', () => { void handleClearAttached(); });
  $('btn-send').addEventListener('click', () => { void handleSend(); });

  // Settings dialog + light-dismiss fallback
  const dlg = $<HTMLDialogElement>('settings-dialog');
  $('btn-settings').addEventListener('click', () => { void openSettings(); });
  $('btn-close-settings').addEventListener('click', () => dlg.close());
  if (!('closedBy' in HTMLDialogElement.prototype)) {
    dlg.addEventListener('click', (event) => {
      if (event.target !== dlg) return;
      const rect = dlg.getBoundingClientRect();
      const inside =
        rect.top <= event.clientY &&
        event.clientY <= rect.top + rect.height &&
        rect.left <= event.clientX &&
        event.clientX <= rect.left + rect.width;
      if (!inside) dlg.close();
    });
  }

  // Keyboard shortcuts: Cmd+, for settings; Cmd+Enter / Shift+Cmd+Enter for Zone 4; j/k for Gateboard
  window.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      hideTooltip();
    }
    if ((e.metaKey || e.ctrlKey) && e.key === ',') {
      e.preventDefault();
      void openSettings();
      return;
    }
    if (dlg.open) return;

    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter' && !isUnbound() && snapshot?.has_go_mod) {
      if (e.shiftKey) {
        if (canContext && staged.size > 0) {
          e.preventDefault();
          void handleAttach();
        }
      } else {
        if (canMessage && staged.size > 0) {
          e.preventDefault();
          void handleSend();
        }
      }
      return;
    }

    const tag = (e.target as HTMLElement | null)?.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;

    if (activeTab === 'gateboard' && !isUnbound() && snapshot?.has_go_mod) {
      if (e.key === 'j') { focusIdx++; renderZone3(); }
      if (e.key === 'k' && focusIdx > 0) { focusIdx--; renderZone3(); }
    }
  });
}

async function boot() {
  wireEvents();

  // Register handlers BEFORE connect() so no tool result is missed
  app.ontoolresult = (result) => {
    if (result?.structuredContent) {
      const incoming = result.structuredContent as unknown as SnapshotPayload;
      if (incoming.workspace_dir && !incoming.needs_workspace) {
        bindGeneration++;
        bindConnecting = false;
        applySnapshot(incoming);
        if (incoming.has_go_mod && (incoming.summary?.truncated_items || incoming.summary?.truncated_coverage)) {
          void hydrateSnapshot(incoming.workspace_dir);
        }
      } else if (!activeWorkspace) {
        applySnapshot(incoming);
      }
    }
  };
  app.onhostcontextchanged = (ctx) => {
    if (ctx.theme) applyDocumentTheme(ctx.theme);
    if (ctx.styles?.variables) applyHostStyleVariables(ctx.styles.variables);
  };

  await app.connect();
  const ctx = app.getHostContext();
  if (ctx?.theme) applyDocumentTheme(ctx.theme);
  if (ctx?.styles?.variables) applyHostStyleVariables(ctx.styles.variables);

  const caps = app.getHostCapabilities();
  canMessage = !!caps?.message;
  canContext = !!caps?.updateModelContext;

  renderAll();
}

boot().catch((err) => {
  showError(`Startup error: ${String(err)}`);
});
