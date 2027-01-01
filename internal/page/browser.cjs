// Run with LYNK_PAGE_DEMO=browser go test -v -count=1 ./internal/page
const { chromium, firefox, webkit } = require('playwright');
const assert = require('node:assert/strict');
const url = process.argv[2];
async function walk(browser, width) {
  const page = await browser.newPage({
    viewport: { width, height: width < 720 ? 844 : 900 },
    colorScheme: process.env.PAGE_SCHEME || 'light',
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
  const more = async (label, scope = page.locator('.head')) => {
    const exact = new RegExp('^' + label.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '$');
    await scope.locator('[hidden] :is(button,a)').filter({ hasText: exact }).first().waitFor({ state: 'attached' });
    await scope.locator('[data-more]').first().click();
    await page.locator('.menu').getByRole('menuitem', { name: label, exact: true }).click();
  };
  const nav = async name => {
    if (width < 720) await click('Menu');
    await page.locator('aside').getByRole('button', { name, exact: true }).first().click();
  };
  const shot = async name => {
    await page.evaluate(() => document.fonts.ready.then(() => Promise.allSettled(
      document.getAnimations().filter(a => a.timeline === document.timeline && a.effect.getTiming().iterations !== Infinity).map(a => a.finished)
    )));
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
  const submit = name => page.locator('#edit footer').getByRole('button', { name, exact: true }).click();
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
    await page.getByText('None yet. It needs a second machine.').waitFor();
    assert.equal(await page.getByRole('button', { name: 'Back up', exact: true }).count(), 0);
    await nav('Home');
    await page.locator('main').getByRole('button', { name: 'Add a machine' }).click();
    await page.locator('#joining').waitFor();
    await shot('join');
    await nav('Crons');
    await page.getByText('No crons', { exact: true }).waitFor();
    await shot('empty');
    await page.goto(url);
    await page.locator('h1').waitFor();
    await page.getByText('An agent is on it', { exact: true }).waitFor();
    await page.getByText(/An agent looked ·/).waitFor();
    await page.getByText('No agent was sent', { exact: true }).first().waitFor();
    await shot('home');
    await click('orchard-monthly-production-report-01 failed');
    await page.getByText(/An agent looked ·/).waitFor();
    await page.getByRole('link', { name: 'Open in T3' }).waitFor();
    assert.equal(await page.locator('.run [hidden] a').getAttribute('href'), 't3-thread://v2/hub/monthly');
    await page.getByRole('button', { name: 'Send an agent', exact: true }).waitFor();
    await shot('failed-cron');
    await nav('Hooks');
    await shot('hooks');
    await resource('deploy-orchard');
    await page.getByText('<b>push-42</b>', { exact: true }).waitFor();
    assert.equal(await page.locator('main b').filter({ hasText: 'push-42' }).count(), 0);
    await shot('hook');
    await more('What arrived', page.locator('.run').first());
    await page.locator('#edit .output').filter({ hasText: '<p>orchard</p>' }).waitFor();
    assert.equal(await page.locator('#edit .output :is(p,b)').count(), 0);
    await shot('delivery');
    await close();
    await page.locator('.run .resource').first().click();
    await page.locator('#edit .output').filter({ hasText: '<strong>Deploy complete</strong>' }).waitFor();
    assert.equal(await page.locator('#edit strong').count(), 0);
    await close();
    await click('Edit');
    assert.equal(await field('command').inputValue(), 'set -e\n./deploy');
    await shot('hook-edit');
    await field('timeout').evaluate(x => { x.value = '11m'; x.dispatchEvent(new Event('input', { bubbles: true })); });
    await click('Save');
    await page.locator('main').getByText('11m').waitFor();
    assert((await page.locator('main').textContent()).includes('set -e\n./deploy'));
    await more('Repeat', page.locator('.run').first());
    assert((await page.locator('#edit details pre').textContent()).includes('hook run deploy-orchard --id latest'));
    await submit('Run again');
    await page.locator('#edit .output').filter({ hasText: '<strong>Deploy complete</strong>' }).waitFor();
    await close();
    await more('New secret');
    await submit('Create secret');
    await page.getByRole('button', { name: 'Copy secret', exact: true }).waitFor();
    await close();
    await page.locator('#edit .copyline').first().waitFor({ state: 'detached' });
    await nav('Hooks');
    await resource('weather');
    await page.getByText('https://hub.example.test:8446/weather/[secret]').waitFor();
    await page.getByText('The private address does not answer.').first().waitFor();
    await more('New secret');
    await submit('Create secret');
    await page.locator('#edit code').filter({ hasText: '/weather/demo-only' }).waitFor();
    await close();
    await page.locator('#edit .copyline').first().waitFor({ state: 'detached' });
    assert(!(await page.locator('body').textContent()).includes('demo-only'));
    await nav('Hooks');
    await click('Create a hook');
    assert.equal(await field('verify').inputValue(), 'standard');
    assert.equal(await field('access').inputValue(), 'private');
    assert(await field('timeout').isHidden());
    await shot('hook-form');
    const hookName = 'report-' + tag;
    await field('name').fill(hookName);
    await field('command').fill('make report');
    await field('readme').fill('Build the garden report when data arrives. If it fails check the output and repeat the delivery.');
    await field('access').selectOption('public');
    let first;
    await page.route('**/api/run', route => {
      const request = route.request().postData();
      if (!first) {
        first = request;
        return route.fulfill({
          contentType: 'application/x-ndjson',
          body: JSON.stringify({ out: 'Open https://login.tailscale.com/f/funnel?node=demo and approve it' }) +
            '\n{"exit":3}\n',
        });
      }
      assert.equal(request, first);
      return route.continue();
    });
    await click('Create');
    await page.locator('#edit a[href="https://login.tailscale.com/f/funnel?node=demo"]').waitFor();
    await shot('approve');
    await click('Try again');
    await page.getByRole('button', { name: 'Copy secret', exact: true }).waitFor();
    await page.unroute('**/api/run');
    await close();
    await resource(hookName);
    await click('Edit');
    await field('command').fill('make new-report');
    await click('Save');
    await page.getByText('make new-report', { exact: true }).waitFor();
    await more('Make private');
    await submit('Make private');
    await page.locator('#edit code').filter({ hasText: ':8446/' + hookName }).waitFor();
    await close();
    await more('Make public');
    await submit('Make public');
    await page.locator('#edit code').filter({ hasText: 'https://hooks.garden.example.test/' + hookName }).waitFor();
    await close();
    await click('Run now');
    await field('body').fill('{"name":"test"}');
    await field('headers').fill('X-Event:push');
    await click('Run');
    await page.locator('#edit .output').filter({ hasText: '<strong>Deploy complete</strong>' }).waitFor();
    await close();
    await more('Stop');
    await click('Start');
    await click('Run now');
    await close();
    await more('Move');
    await field('to').selectOption('studio');
    await page.locator('#edit button.k').click();
    await page.locator('.status').getByText('Waiting', { exact: true }).waitFor();
    await page.locator('.facts').getByText('studio', { exact: true }).waitFor();
    await more('Remove');
    assert(await page.locator('#edit [data-cancel]').evaluate(el => el === document.activeElement));
    await submit('Remove hook');
    await page.getByRole('heading', { name: 'Hook removed' }).waitFor();
    await close();
    await page.getByRole('heading', { name: /need.* a look/ }).waitFor();
    await nav('Tasks');
    await shot('tasks');
    await resource('draft-reply');
    await page.locator('a[href="t3-thread://v2/hub/draft"]').filter({ hasText: 'Open in T3' }).waitFor();
    await shot('task-detail');
    await click('Try it out');
    await field('data').fill('An order for apples');
    await click('Run');
    await page.locator('#edit .output').filter({hasText: /ready on Friday/}).waitFor();
    await close();
    await click('Edit');
    await field('limit').fill('34');
    await click('Save');
    await page.getByText('34 in 24 hours', { exact: true }).waitFor();
    await nav('Work');
    await shot('work');
    await page.locator('[data-go="work:harvest/check-42"]').click();
    await page.getByText('worktrees/harvest').waitFor();
    await page.locator('a[href="t3-thread://v2/hub/harvest"]').filter({ hasText: 'Open in T3' }).waitFor();
    await shot('work-detail');
    await more('Show attempts');
    await page.locator('#edit').getByText('Attempt 1 · completed').waitFor();
    await close();
    await more('Retry');
    await page.getByText(/two agents/).waitFor();
    await close();
    await page.keyboard.press('Control+k');
    await page.getByRole('combobox').fill('weather-review');
    await page.keyboard.press('Enter');
    await page.getByText('T3 Code on studio did not confirm the start.').waitFor();
    await shot('work-unconfirmed');
    await nav('Settings');
    await page.getByText('PostHog', { exact: true }).scrollIntoViewIfNeeded();
    await shot('posthog');
    await click('Add connection');
    await shot('posthog-form');
    await field('name').fill(hookName);
    await field('id').fill('123');
    await field('secret').fill('demo-only');
    assert(!(await page.locator('#edit details pre').textContent()).includes('demo-only'));
    await click('Connect');
    await page.locator('[id="posthog:' + hookName + '"]').getByText('Check').click();
    await page.getByText('Query access works.').waitFor();
    await close();
    await nav('Home');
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
      assert(await page.locator('.bar [data-drawer]').evaluate(el => el === document.activeElement));
    }
    await page.locator('.mt.away').first().click();
    await shot('away');
    await nav('Home');
    await page.getByText('Stopped by its own check: two sources differ').waitFor();
    await click('2 parts of reports are down');
    await page.getByText('Stopped by its own check').scrollIntoViewIfNeeded();
    for (const name of ['Send an agent', 'Mute', 'Run again'])
      await page.getByRole('button', { name, exact: true }).waitFor();
    if (process.env.PAGE_SHOTS) await page.locator('.toast.on').waitFor({ state: 'detached' });
    await shot('watched');
    await click('Send an agent');
    await page.getByRole('heading', { name: 'Send an agent to reports?' }).waitFor();
    assert(await page.locator('#edit [data-cancel]').evaluate(el => el === document.activeElement));
    await shot('agent-confirm');
    await submit('Send agent');
    await page.locator('#edit').getByText('An agent is on it').waitFor();
    assert.equal(await page.locator('#edit').getByRole('link', { name: 'Open in T3' }).getAttribute('href'), 't3-thread://v2/studio/reports');
    await shot('agent-sent');
    await close();
    await nav('hub');
    await shot('machine');
    const heading = page.locator('main h1').first();
    await heading.evaluate(el => (el.textContent = 'a'.repeat(63)));
    await shot('long-name');
    await heading.evaluate(el => (el.textContent = 'hub'));
    await click('Configure');
    await shot('machine-options');
    await page.mouse.click(2, 2);
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await page.locator('[data-group="crons"]').selectOption('prefer');
    const alwaysSwitch = page.getByRole('switch', { name: 'Always on' });
    const wasAlways = await alwaysSwitch.getAttribute('aria-checked');
    await alwaysSwitch.click();
    await page.locator('.toast.on').getByText('Saved').waitFor();
    assert.equal(await alwaysSwitch.getAttribute('aria-checked'), wasAlways === 'true' ? 'false' : 'true');
    await alwaysSwitch.click();
    await page.locator('.toast.on').getByText('Saved').waitFor();
    assert.equal(await alwaysSwitch.getAttribute('aria-checked'), wasAlways);
    await click('Edit');
    await field('note').fill('Use for weekend builds');
    await page.mouse.click(2, 2);
    assert(await field('note').isVisible());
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
    await page.locator('#edit .say').evaluate(el => (el.scrollTop = 0));
    await shot('editor');
    const name = 'harvest-' + tag;
    await field('name').fill(name);
    await field('command').fill('make harvest');
    await field('readme').fill(
      'Collect ripe fruit from the orchard each morning and write a report. Retry the job if the weather service fails.'
    );
    await click('Preview');
    await submit('Create');
    await resource(name);
    await click('Edit');
    await field('command').fill('make harvest-all');
    await click('Save');
    await page.getByText('make harvest-all', { exact: true }).waitFor();
    await more('Pause');
    await more('Resume');
    await shot('cron');
    await click('Run now');
    await page.getByText(/Report complete/).waitFor();
    assert(await page.locator('#edit .k').isEnabled());
    await close();
    await more('Change history');
    await page.locator('#edit').getByText('Edit cron').waitFor();
    await close();
    await nav('Sites');
    await nav('Settings');
    await page.locator('.entry').filter({ hasText: 'Public domain' }).getByRole('button').click();
    await field('route').selectOption('tunnel');
    await field('file').fill('tmp/tunnel');
    await field('route').selectOption('port');
    assert(await field('file').isHidden());
    await click('Check domain');
    await page.getByText('DNS record').waitFor();
    await close();
    await nav('Sites');
    await resource('orchard');
    await page.getByText(/Next backup/).waitFor();
    await page.getByText(/Every day at 03:00/).waitFor();
    assert((await page.getByRole('button', { name: 'Keep', exact: true }).count()) === 0);
    await page.getByText(/The disk of hub reported errors/).waitFor();
    await shot('site');
    await more('Make private');
    await page.getByText('Only devices in your Tailscale network will be able to open the site.').waitFor();
    await page.locator('#edit [data-cancel]').click();
    await click('Edit');
    assert.equal(await field('limit').inputValue(), '10m');
    await shot('site-options');
    await close();
    await click('Configure');
    assert.equal(await field('when').inputValue(), '0 3 * * *');
    await shot('backup');
    await close();
    await page.getByText('Receiving on studio').waitFor();
    await resource('Backups and saved copies');
    await page.getByText('Left here when the site moved away').waitFor();
    await shot('saved');
    await page.locator('[data-clean="hub"]').click();
    await page.getByText('left on hub (one copy) will be deleted for good').waitFor();
    await close();
    await more('Move');
    assert((await field('data').inputValue()).includes(':'));
    await field('gone').selectOption('yes');
    await page.locator('dialog [name="copy"] option[value="2026-02-14"]').waitFor({ state: 'attached' });
    assert(await page.locator('dialog [name="copy"] option[value="2026-02-13"]').evaluate(el => el.disabled));
    await shot('move-lost');
    await close();
    // Restore can't be sent before the backups are known.
    assert(
      await page.evaluate(() => {
        [...document.querySelectorAll('.network button')].find(x => x.textContent === 'Restore').click();
        return document.querySelector('#edit .k').disabled;
      })
    );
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
    await more('Remove');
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
    await more('Remove password');
    await page.getByText(/can open the site without a password/).waitFor();
    await page.locator('#edit [data-cancel]').click();
    await more('Stop');
    await submit('Stop');
    await page.locator('.status').getByText('Stopped', { exact: true }).waitFor();
    await page.locator('.head [data-more]').first().click();
    await page.locator('.menu').getByRole('menuitem', { name: 'Start', exact: true }).waitFor();
    await page.keyboard.press('Escape');
    await nav('Projects');
    await resource('orchard');
    await page.getByText('Orchard API').waitFor();
    await page.getByText(/Not on away, studio/).waitFor();
    await page.getByRole('button', { name: 'Sync to studio' }).waitFor();
    await shot('project');
    for (const copy of ['spring-copy', '/demo/worktrees/harvest']) {
      await page.locator('.entry').filter({ hasText: copy }).locator('[data-more]').click();
      await page.locator('.menu').getByRole('menuitem', { name: 'Reset' }).click();
      await submit('Reset copy');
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
    await nav('Servers');
    assert.equal(await page.getByText('checkout').count(), 0);
    assert.equal(await page.getByText('com.example.notes').isVisible(), false); // an app of the Mac is folded away
    await shot('servers');
    await click('studio');
    await page.getByText('irrigation').waitFor({ state: 'detached' });
    await page.getByText('Apps, databases and parts of sites (2)').click();
    await page.getByText('com.example.notes').waitFor();
    await nav('Simulators');
    const sim = name => page.locator('.sim').filter({ hasText: name });
    await sim('basket').getByText('studio: too little free memory').waitFor();
    await sim('orders').getByText('Starting on studio').waitFor(); // one card, though the hub and the machine both tell of it
    const screen = sim('checkout').locator('img');
    const shown = await screen.getAttribute('src');
    await page.waitForFunction(was => document.querySelector('[data-live$=checkout]').getAttribute('src') !== was, shown);
    await page.waitForFunction(() => document.querySelector('[data-live$=checkout]').naturalWidth > 0);
    await sim('iPad mini').getByText('Protected').waitFor();
    assert.equal(await sim('iPad mini').locator('[data-more]').count(), 0);
    await shot('simulators');
    await page.evaluate(() => (document.querySelector('#updated').hidden = false));
    await sim('checkout').locator('[data-more]').click();
    await page.locator('#updated').waitFor({ state: 'hidden' }); // it would cover the menu
    await shot('simulator-menu');
    await page.keyboard.press('Escape');
    await page.locator('#updated').waitFor();
    await page.evaluate(() => (document.querySelector('#updated').hidden = true));
    assert.equal(await sim('checkout').locator('.cap a').first().getAttribute('href'), '/simulator/?on=studio&name=checkout');
    await click('Add a simulator');
    await field('device').selectOption('iPhone Duo');
    assert((await page.locator('#edit details pre').textContent()).includes("simulator add phone --hours 2 --device 'iPhone Duo'"));
    await shot('add-simulator');
    await submit('Add');
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await more('Keep longer', sim('checkout'));
    assert((await page.locator('#edit details pre').textContent()).includes('simulator keep checkout --hours 4'));
    await submit('Keep');
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await more('Remove', sim('checkout'));
    await submit('Remove simulator');
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await nav('Servers');
    await click('All');
    await resource('orchard');
    await click('Logs');
    await page.getByText(/Report complete/).waitFor();
    assert(await page.locator('#edit .k').isEnabled());
    await close();
    await nav('Settings');
    await shot('settings');
    await click('Go back');
    assert((await page.locator('#edit details pre').textContent()).includes('--all --back'));
    await submit('Go back');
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
    await page.locator('.resource').first().waitFor();
    await shot('commands');
    await resource('lynk cron run');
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
    if (browser.browserType().name() === 'chromium') {
      // A phone may draw its clock or camera over the sides of the page: no button may be under them.
      const [full, left, right] = width < 720 ? [466, 0, 84] : [width, 50, 84]; // 466: a folded iPhone Duo
      const { height } = page.viewportSize();
      const cdp = await page.context().newCDPSession(page);
      await page.setViewportSize({ width: full, height });
      await cdp.send('Emulation.setSafeAreaInsetsOverride', { insets: { top: 0, left, bottom: 0, right } });
      await shot('viewer-sides');
      for (const b of await page.locator('.view header button:visible' + (width < 720 ? '' : ', .side button:visible')).all()) {
        const at = await b.boundingBox();
        assert(at.x >= left && at.x + at.width <= full - right, tag + ' covered: ' + (await b.getAttribute('aria-label')));
      }
      await cdp.send('Emulation.setSafeAreaInsetsOverride', { insets: { top: 0, left: 0, bottom: 0, right: 0 } });
      await page.setViewportSize({ width, height });
    }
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
// An open iPhone Duo on its side, by touch: what stands beside what, the way back, and folding with work half done.
async function touch(browser) {
  const name = browser.browserType().name() + '-951';
  const context = await browser.newContext({ viewport: { width: 951, height: 537 }, hasTouch: true, isMobile: true });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('console', m => m.type() === 'error' && errors.push(m.text()));
  const title = () => page.locator('.detail h1').textContent();
  const row = text => page.locator('.list .resource').filter({ hasText: text }).first();
  const tab = text => page.locator('.rail').getByRole('button', { name: text, exact: true }).tap();
  const top = where => page.locator(where).evaluate(el => Math.round(el.scrollTop));
  const scroll = async (where, by) => {
    await page.locator(where).evaluate((el, by) => (el.scrollTop = by), by);
    await page.waitForTimeout(200);
  };
  const near = (a, b, what) => assert(Math.abs(a - b) <= 2, `${name} ${what}: ${a}, not ${b}`);
  const shot = async what => {
    if (process.env.PAGE_SHOTS) {
      await page.waitForTimeout(400);
      await page.screenshot({ path: `${process.env.PAGE_SHOTS}/${name}-${what}.png` });
    }
  };
  // Nothing is cut at the side, and everything in sight can be hit: its own box, or what its ::before or ::after adds.
  const fits = async what => {
    const bad = await page.evaluate(() => {
      const wide = [...document.querySelectorAll('main,.pane,dialog[open]')].filter(x => x.scrollWidth > x.clientWidth + 1);
      const small = [...document.querySelectorAll('.rail button,main button,main summary')].filter(x => {
        const r = x.getBoundingClientRect();
        if (!r.width || r.bottom <= 0 || r.top >= innerHeight) return false;
        const more = ['::before', '::after'].map(p => getComputedStyle(x, p)).filter(c => c.position === 'absolute' && c.content !== 'none');
        return Math.max(r.height, ...more.map(c => parseFloat(c.height) || 0)) < 39.5;
      });
      return [...wide.map(x => 'wide ' + x.className), ...small.map(x => 'small ' + x.textContent.trim().slice(0, 30))];
    });
    assert.deepEqual(bad, [], name + ' ' + what);
    await shot(what);
  };
  try {
    await page.goto(url);
    await page.locator('.rail [aria-current]').waitFor();
    await fits('home');
    // A section shows its first problem, and the list stays while one goes through it.
    await page.locator('.rail').getByRole('button', { name: 'More' }).tap();
    await page.locator('aside').getByRole('button', { name: 'Crons', exact: true }).tap();
    assert.equal(await title(), 'orchard-monthly-production-report-01');
    await fits('crons');
    await scroll('.list', 400);
    const chosen = page.locator('.list .resource').nth(8);
    const want = await chosen.locator('b').textContent();
    await chosen.tap();
    assert.equal(await title(), want);
    near(await top('.list'), 400, 'the list after a choice');
    assert.equal(await page.locator('.list [aria-current] b').textContent(), want);
    assert.equal(await page.locator('.detail .back').count(), 0);
    // Folded, what was chosen has the page and its way back leads to the list. Unfolded, all is as it was.
    await page.setViewportSize({ width: 382, height: 580 });
    await page.locator('.pane').first().waitFor({ state: 'detached' });
    assert.equal(await page.locator('main h1').textContent(), want);
    assert.equal((await page.locator('.back').textContent()).trim(), 'Crons');
    await shot('folded');
    await page.setViewportSize({ width: 951, height: 585 });
    await page.locator('.list').waitFor();
    await page.waitForTimeout(200);
    near(await top('.list'), 400, 'the list after folding');
    assert.equal(await title(), want);
    // Back leaves the section, and forward finds the same place again.
    await page.goBack();
    await page.locator('.issues').waitFor();
    await page.goForward();
    await page.locator('.list').waitFor();
    near(await top('.list'), 400, 'the list after going forward');
    // The section one is in goes to the top. From Home a problem opens beside its list, with the way back.
    await tab('Home');
    await scroll('main', 300);
    const told = page.locator('.told[data-go^="cron:"]').first();
    await told.evaluate(el => el.scrollIntoView({ block: 'center' }));
    await page.waitForTimeout(200);
    const was = await top('main');
    await told.tap();
    await page.locator('.detail .back', { hasText: 'Home' }).tap();
    await page.locator('.issues').waitFor();
    near(await top('main'), was, 'Home after going back');
    await tab('Home');
    await page.waitForFunction(() => document.querySelector('main').scrollTop === 0);
    // A search takes the place of its dialog: one step back is the page before.
    await tab('Search');
    await page.getByRole('combobox').fill('orchard notes');
    await page.locator('.sr li').first().tap();
    await page.locator('.view iframe').first().waitFor();
    await fits('viewer');
    await page.locator('.view [data-close]').tap();
    await page.locator('.view').waitFor({ state: 'detached' });
    assert.equal(new URL(page.url()).hash.slice(1) || 'home', 'home');
    await page.waitForFunction(() => !history.state.dialog);
    // A link inside an artifact makes an entry of its own. Closing still takes one press and leaves the address right.
    await tab('Artifacts');
    await page.locator('main [data-open^="art:"]').first().tap();
    const frame = await (await page.locator('.view iframe').first().elementHandle()).contentFrame();
    await frame.locator('h1').waitFor();
    await frame.evaluate(() => void (location.hash = 'part'));
    await page.locator('.view [data-close]').tap();
    await page.locator('.view').waitFor({ state: 'detached' });
    await page.waitForFunction(() => location.hash === '#artifacts');
    await page.waitForTimeout(900);
    assert.equal(await page.locator('.view').count(), 0);
    await tab('Home');
    // A search for another one of the same section takes its place: back leaves the section. So it does after a reload
    // with a dialog open.
    await told.tap();
    await page.locator('.list').waitFor();
    await tab('Search');
    await page.getByRole('combobox').fill('production-report-07');
    await page.locator('.sr li').first().tap();
    await page.locator('.detail h1', { hasText: '-07' }).waitFor();
    await page.waitForFunction(() => !history.state.dialog && history.state.chosen);
    await page.locator('.detail').getByRole('button', { name: 'Edit', exact: true }).tap();
    await page.locator('#edit[open]').waitFor();
    await page.reload();
    await page.locator('.detail h1', { hasText: '-07' }).waitFor();
    await page.waitForFunction(() => !history.state.dialog);
    await page.goBack();
    await page.locator('.issues').waitFor();
    // A form half written survives folding, and every step back is one step.
    await tab('Sites');
    await page.locator('.list').getByRole('button', { name: 'Create a site' }).tap();
    await page.locator('#edit [name=name]').fill('half-written');
    for (const [width, height] of [[669, 867], [382, 580], [951, 537]]) {
      await page.setViewportSize({ width, height });
      assert.equal(await page.locator('#edit [name=name]').inputValue(), 'half-written');
    }
    await shot('form');
    await page.goBack();
    await page.locator('#edit').waitFor({ state: 'hidden' });
    await page.locator('.list').waitFor();
    await page.goBack();
    await page.locator('.issues').waitFor();
    for (const section of ['Artifacts', 'Simulators', 'Machines']) {
      await tab(section);
      await fits(section);
    }
    await page.reload();
    await page.locator('.rail [aria-current]', { hasText: 'Machines' }).waitFor();
    if (browser.browserType().name() === 'chromium') {
      // On the Home Screen the clock has a strip on the right. The rail and its drawer go there, below it.
      const cdp = await page.context().newCDPSession(page);
      await page.setViewportSize({ width: 951, height: 669 });
      await cdp.send('Emulation.setSafeAreaInsetsOverride', { insets: { top: 83, left: 0, bottom: 34, right: 84 } });
      await page.locator('.beside-clock').waitFor();
      await fits('clock');
      for (const b of await page.locator('.rail button').all()) {
        const at = await b.boundingBox();
        assert(at.x >= 951 - 84 && at.y >= 112 && at.y + at.height <= 669 - 34, 'under the clock: ' + (await b.textContent()));
      }
      await page.locator('.rail').getByRole('button', { name: 'More' }).tap();
      await page.waitForTimeout(400);
      const at = await page.locator('.side .nav').first().boundingBox();
      assert(at.x > 500 && at.x + at.width <= 951 - 84, 'the drawer beside the clock');
      await shot('clock-drawer');
    }
    assert.deepEqual(errors, []);
    console.log(name, 'passed');
  } catch (e) {
    process.env.PAGE_SHOTS && (await page.screenshot({ path: `${process.env.PAGE_SHOTS}/${name}-failure.png` }).catch(() => {}));
    throw e;
  } finally {
    await context.close();
  }
}
(async () => {
  // PAGE_ONLY=chromium-390 walks one browser at one width, 951 by touch. WebKit, Safari's engine, only when asked for.
  const only = (process.env.PAGE_ONLY || '').split('-');
  for (const engine of only[0] ? [{ chromium, firefox, webkit }[only[0]]] : [chromium, firefox]) {
    const browser = await engine.launch();
    try {
      for (const width of only[1] ? [+only[1]] : engine === chromium ? [1280, 390, 951] : [1280, 390])
        await (width === 951 ? touch(browser) : walk(browser, width));
    } finally {
      await browser.close();
    }
  }
})().catch(err => {
  console.error(err);
  process.exitCode = 1;
});
