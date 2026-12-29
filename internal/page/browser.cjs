// Run with LYNK_PAGE_DEMO=browser go test -v -count=1 ./internal/page
const { chromium, firefox } = require('playwright');
const assert = require('node:assert/strict');
const url = process.argv[2];
async function walk(browser, width) {
  const page = await browser.newPage({
    viewport: { width, height: width < 720 ? 844 : 900 },
    reducedMotion: width < 720 ? 'reduce' : 'no-preference',
  });
  const tag = browser.browserType().name() + '-' + width;
  await page.addInitScript(() => {
    const ES = window.EventSource;
    window.streams = [];
    window.EventSource = class extends ES {
      constructor(...args) {
        super(...args);
        window.streams.push(this);
      }
    };
  });
  const errors = [];
  page.on('pageerror', e => {
    console.error(e.message, e.stack);
    errors.push(e.message);
  });
  page.on('console', msg => {
    if (msg.type() === 'error') {
      console.error(msg.text());
      errors.push(msg.text());
    }
  });
  page.on('response', r => {
    if (r.status() >= 400) console.log(r.status(), new URL(r.url()).pathname);
  });
  page.setDefaultTimeout(10000);
  const click = label => page.getByRole('button', { name: label, exact: true }).first().click();
  const nav = async name => {
    if (width < 720) await click('Menu');
    await page.locator('aside').getByRole('button', { name, exact: true }).first().click();
  };
  const shot = async name => {
    await page.waitForTimeout(240);
    if (process.env.PAGE_SHOTS)
      await page.screenshot({ path: process.env.PAGE_SHOTS + '/' + tag + '-' + name + '.png' });
    const overflow = await page.evaluate(() =>
      [document.querySelector('main'), ...document.querySelectorAll('dialog[open],.network')].some(
        el => el.scrollWidth > el.clientWidth + 1
      )
    );
    assert(!overflow, tag + ' overflow on ' + name);
  };
  const field = k => page.locator('#edit [name="' + k + '"]');
  const resource = name => page.locator('.resource').filter({ hasText: name }).first().click();
  const close = () => page.locator('#edit [data-dismiss]').click();
  try {
    await page.goto(process.argv[3]);
    await page.getByRole('heading', { name: 'Set up Garden' }).waitFor();
    await page.getByText(/Keep T3 running/).waitFor();
    await page.getByRole('button', { name: 'Run automatic steps' }).waitFor();
    await shot('setup');
    await nav('Settings');
    await click('Move hub');
    await page.getByText('No other machine is online.').waitFor();
    assert(await page.locator('#edit button.k').isDisabled());
    await page.goBack();
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await click('Back up');
    assert(await page.locator('#edit button.k').isDisabled());
    await close();
    await nav('Home');
    await page.locator('main').getByRole('button', { name: 'Add a machine' }).click();
    await page.locator('#joining').waitFor();
    await shot('join');
    await nav('Crons');
    await page.getByText('No crons', { exact: true }).waitFor();
    await shot('empty');
    await page.goto(url);
    await page.locator('h1').waitFor();
    await shot('home');
    assert.equal(
      await page.evaluate(() => {
        const timer = window.setTimeout;
        let retry;
        window.setTimeout = (cb, t, ...args) => (t === 5000 ? ((retry = cb), 0) : timer(cb, t, ...args));
        const stream = window.streams.at(-1);
        stream.close();
        stream.onerror();
        window.setTimeout = timer;
        document.dispatchEvent(new Event('visibilitychange'));
        retry?.();
        for (let i = 0; i < 5; i++) document.dispatchEvent(new Event('visibilitychange'));
        return window.streams.filter(stream => stream.readyState !== EventSource.CLOSED).length;
      }),
      1
    );
    if (width < 720) {
      assert(await page.locator('aside').evaluate(el => el.inert));
      await click('Menu');
      await page.keyboard.press('Escape');
      assert(await page.locator('[data-drawer]').evaluate(el => el === document.activeElement));
    }
    await page.locator('.mt.away').first().click();
    await shot('away');
    await nav('Home');
    await page.locator('main').getByRole('button', { name: 'studio', exact: true }).first().click();
    await page.getByText('stopped by its own check').scrollIntoViewIfNeeded();
    for (const name of ['Start an agent', 'Hide', 'Run again'])
      await page.getByRole('button', { name, exact: true }).waitFor();
    await shot('watched');
    await nav('hub');
    await shot('machine');
    const heading = page.locator('main h1').first();
    await heading.evaluate(el => (el.textContent = 'a'.repeat(63)));
    await shot('long-name');
    await heading.evaluate(el => (el.textContent = 'hub'));
    await click('Configure machine');
    await shot('machine-options');
    await close();
    await page.locator('[data-group="crons"]').selectOption('prefer');
    await click('Edit');
    await field('note').fill('Use for weekend builds');
    assert(await page.evaluate(() => !dispatchEvent(new Event('beforeunload', { cancelable: true }))));
    await click('Save');
    await page.locator('#box').getByText('Use for weekend builds', { exact: true }).waitFor();
    await nav('Crons');
    await shot('crons');
    await click('Create a cron');
    await page.locator('#times tbody tr').nth(4).waitFor();
    assert(await field('when').isHidden());
    assert(await field('timeout').isHidden());
    await field('zone').fill(await page.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone));
    await page.locator('#times th:only-child').waitFor();
    const save = page.locator('#edit button.k');
    const visible = () =>
      save.evaluate(el => {
        const { top, bottom } = el.getBoundingClientRect(),
          box = el.closest('dialog').getBoundingClientRect();
        return top >= box.top && bottom <= box.bottom;
      });
    assert(await visible(), 'Save not visible');
    await field('zone').fill('Nowhere/Invalid');
    await page.getByText(/Use a time zone/).waitFor();
    assert(await field('zone').evaluate(el => !el.validity.valid));
    await field('preset').selectOption('');
    await field('when').fill('15 7 * * *');
    await field('zone').fill('Pacific/Auckland');
    await page.locator('#times th').nth(1).waitFor();
    await field('readme').scrollIntoViewIfNeeded();
    assert(await visible());
    await shot('schedule');
    await field('preset').selectOption('0 9 * * *');
    await page.locator('.cron-scroll').evaluate(el => (el.scrollTop = 0));
    await shot('editor');
    const name = 'harvest-' + tag;
    await field('name').fill(name);
    await field('command').fill('make harvest');
    await field('readme').fill(
      'Collect ripe fruit from the orchard each morning and write a report. Retry the job if the weather service fails.'
    );
    await click('Preview');
    await click('Save');
    await resource(name);
    await click('Edit');
    await field('command').fill('make harvest-all');
    await click('Save');
    await page.getByText('make harvest-all', { exact: true }).waitFor();
    await click('Pause');
    await click('Resume');
    await shot('cron');
    await click('Run now');
    await page.getByText(/Report complete/).waitFor();
    assert(await page.locator('#edit .k').isEnabled());
    await close();
    await click('Change history');
    await page.locator('#edit').getByText('Edit cron').waitFor();
    await close();
    await nav('Sites');
    await click('Domain');
    await field('route').selectOption('tunnel');
    await field('file').fill('tmp/tunnel');
    await field('route').selectOption('port');
    assert(await field('file').isHidden());
    await click('Check domain');
    await page.getByText('DNS record').waitFor();
    await close();
    await resource('orchard');
    await page.getByText(/Next backup/).waitFor();
    await page.getByText(/Every day at 03:00/).waitFor();
    assert((await page.getByRole('button', { name: 'Keep', exact: true }).count()) === 0);
    await page.getByText(/Its disk reported errors/).waitFor();
    await shot('site');
    await click('Edit site');
    assert.equal(await field('limit').inputValue(), '10m');
    await shot('site-options');
    await close();
    await click('Configure');
    assert.equal(await field('when').inputValue(), '0 3 * * *');
    await shot('backup');
    await close();
    await page.getByText('Receiving on studio').waitFor();
    await click('View');
    await page.getByText('Left here when the site moved away').waitFor();
    await shot('saved');
    await click('Delete all of these on hub');
    await page.getByText('will be deleted for good').waitFor();
    await close();
    await click('Move');
    assert((await field('data').inputValue()).includes(':'));
    await field('gone').selectOption('yes');
    await page.locator('dialog [name="copy"] option[value="2026-02-14"]').waitFor({ state: 'attached' });
    assert(await page.locator('dialog [name="copy"] option[value="2026-02-13"]').evaluate(el => el.disabled));
    await shot('move-lost');
    await close();
    await click('Restore');
    await field('copy').selectOption('2026-02-14');
    assert(!(await field('copy').innerText()).includes('Latest'));
    await shot('restore');
    await page.locator('#edit .k').click();
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await click('Set keys');
    await click('Add another key');
    assert(await field('val1').isVisible());
    await shot('keys');
    for (const i of [0, 1]) {
      await field('key' + i).fill('OPTION_' + i);
      await field('val' + i).fill('demo');
    }
    await page.locator('#edit .k').click();
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await click('Set keys');
    await click('Remove REGION');
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await click('Remove');
    await page.getByText(/Managed data stays/).waitFor();
    await close();
    await click('View files');
    await page.getByText('compose.json').waitFor();
    await close();
    await nav('Sites');
    await click('Create a site');
    await field('name').fill(name);
    await field('folder').fill('demo');
    await click('Show plan');
    await page.getByText('Most free space').waitFor();
    await shot('plan');
    await click('Publish');
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await resource(name);
    await click('Stop');
    await page.getByRole('button', { name: 'Start', exact: true }).waitFor();
    await nav('Projects');
    await resource('orchard');
    await page.getByText('Orchard API').waitFor();
    await page.getByText(/Not on away, studio/).waitFor();
    await page.getByRole('button', { name: 'Sync to studio' }).waitFor();
    await shot('project');
    for (const copy of ['spring-copy', '/demo/worktrees/harvest']) {
      await page.locator('.entry').filter({ hasText: copy }).getByText('Reset', { exact: true }).click();
      await click('Confirm');
      await page.locator('#edit').waitFor({ state: 'hidden' });
    }
    assert.equal(await page.locator('.entry').filter({ hasText: 'Shared template' }).locator('button').count(), 0);
    await click('Edit');
    await shot('edit-project');
    await close();
    await click('Manage keys');
    await close();
    await nav('Servers');
    await resource('orchard');
    await shot('server');
    await click('Logs');
    await page.getByText(/Report complete/).waitFor();
    assert(await page.locator('#edit .k').isEnabled());
    await close();
    await nav('Settings');
    await shot('settings');
    await click('Go back');
    assert((await page.locator('#edit details pre').textContent()).includes('--all --back'));
    await click('Confirm');
    await page.getByText(/LYNK restarted/).waitFor();
    await page.locator('#updated').waitFor();
    await close();
    await click('Configure');
    await field('webhook').fill('https://example.test/notify');
    assert(!(await page.locator('#edit details pre').textContent()).includes('example.test'));
    await close();
    await click('Back up');
    await field('to').waitFor();
    await close();
    await nav('Commands');
    await page.reload();
    await page.locator('.entry').first().waitFor();
    await shot('commands');
    await page.locator('.entry').filter({ hasText: 'lynk cron run' }).first().locator('button').click();
    await page
      .locator('#edit')
      .getByText(/Report complete/)
      .waitFor();
    await close();
    await nav('Artifacts');
    await shot('artifacts');
    await page.keyboard.press('Control+k');
    await page.getByRole('combobox').fill('orchard notes');
    await shot('search');
    await page.keyboard.press('Enter');
    await page.locator('.view iframe').first().waitFor();
    await shot('viewer');
    await page.locator('[data-panel="history"]').first().click();
    await shot('history');
    await page.reload();
    await page.locator('.view iframe').first().waitFor();
    assert.deepEqual(errors, []);
    console.log(tag, 'passed');
  } catch (e) {
    await shot('failure').catch(() => {}); // the first problem is the one to show
    throw e;
  } finally {
    await page.close();
  }
}
(async () => {
  // PAGE_ONLY=chromium-390 walks one browser at one width.
  const only = (process.env.PAGE_ONLY || '').split('-');
  for (const engine of [chromium, firefox].filter(b => !only[0] || b.name() === only[0])) {
    const browser = await engine.launch();
    try {
      for (const width of only[1] ? [+only[1]] : [1280, 390]) await walk(browser, width);
    } finally {
      await browser.close();
    }
  }
})().catch(err => {
  console.error(err);
  process.exitCode = 1;
});
