import assert from 'node:assert/strict';
import { resolve } from 'node:path';
import { describe, it } from 'node:test';
import { runSmokeChecks } from '@danicat/mcp-app-kit-ui/smoke';

const APP_HTML = resolve(import.meta.dirname, '../internal/mcpapp/dist/app.html');

describe('GoDoctor app.html smoke checks', () => {
  it('passes Tier 1 static audit and honest Tier 2 headless browser verification', async () => {
    const report = await runSmokeChecks(APP_HTML, {
      requireBrowser: false,
      requireKitTokens: true,
      requireContainerQueries: true,
      requireThemeRules: true,
      viewportWidths: [380, 720],
      themes: ['light', 'dark'],
    });

    assert.equal(report.ok, true, JSON.stringify(report, null, 2));
    assert.equal(report.audit.ok, true, JSON.stringify(report.audit.issues, null, 2));
    assert.equal(report.audit.issues.length, 0, JSON.stringify(report.audit.issues, null, 2));

    assert.ok(
      report.browser.status === 'passed' || report.browser.status === 'skipped',
      `Unexpected browser.status=${report.browser.status}: ${report.browser.details.join('; ')}`,
    );
    if (report.browser.status === 'passed') {
      assert.equal(report.browser.executed, true);
      assert.equal(report.browser.kind, 'playwright');
    } else {
      assert.equal(report.browser.executed, false);
      assert.equal(report.browser.kind, 'none');
      assert.ok(report.browser.reason && report.browser.reason.length > 0);
    }
  });
});
