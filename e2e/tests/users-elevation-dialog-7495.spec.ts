import { test, expect } from './fixtures';
import type { BrowserContext, Page } from '@playwright/test';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { execFileSync } from 'child_process';
import { readdirSync } from 'fs';
import { markTourDone, userIdByUsername } from './helpers';

// ut-docs#7495 (Tester): the manager-PIN prompt raised from INSIDE the Users
// record dialog. Both dialogs are non-modal (.show(), guard-no-showmodal),
// position: fixed, z-index 500 (#elevation-modal and .record-dialog), so
// which one paints on top is decided by DOM order alone. This pins it: the
// prompt is the topmost element at its own centre and PIN field, its PIN
// field is focused, and Escape closes only the prompt.
//
// The prompt only appears when the session lost user_management after the
// page loaded (every role that can open /users holds it), so the super admin
// revokes it from the manager role between the manager opening the dialog
// and submitting, then grants it back.

test.describe.configure({ mode: 'serial' });

const RUN = Date.now().toString(36).toLowerCase();
const MANAGER_PIN = '735186';
const MANAGER_USER = 'mgr7495' + RUN;
const CASHIER_USER = 'csh7495' + RUN;

let till: WorkerTill;
let adminCtx: BrowserContext;
let admin: Page;
let mgrCtx: BrowserContext;
let mgr: Page;

async function pinLogin(p: Page, pin: string) {
  await p.goto('/login');
  for (const d of pin.split('')) {
    await p.locator('.pin-pad button').getByText(d, { exact: true }).click();
  }
  await p.locator('button[type=submit].pin-key').click();
  await p.waitForURL((u) => !u.pathname.includes('/login'));
  await markTourDone(p);
}

// Stands in for a super admin un-ticking user_management for the manager
// role in the permission grid (the worker till's wizard admin is a plain
// admin and can't): the same role_permissions row, edited out of band, plus
// the generation bump that invalidates the permission cache.
let managerID = '';
function dbPath(): string {
  const dir = till.dataDir!;
  const f = readdirSync(dir).find((n) => n.endsWith('.db'));
  if (!f) throw new Error('no .db in ' + dir + ': ' + readdirSync(dir).join(','));
  return dir + '/' + f;
}
async function setManagerUserManagement(granted: '0' | '1') {
  const sql = `UPDATE role_permissions SET granted = ${granted} WHERE role='manager' AND action='user_management'; UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;`;
  execFileSync('sqlite3', [dbPath(), sql]);
}

test.beforeAll(async ({ browser }, workerInfo) => {
  test.setTimeout(300_000);
  till = await startWorkerTill(workerInfo.parallelIndex, { auth: true });
  adminCtx = await browser.newContext({ baseURL: till.url, viewport: { width: 1024, height: 600 } });
  admin = await adminCtx.newPage();
  await pinLogin(admin, till.adminPin!);
  for (const [u, role] of [[MANAGER_USER, 'manager'], [CASHIER_USER, 'cashier']] as const) {
    const created = await admin.request.post('/api/users', { form: { username: u, display_name: u, role } });
    expect(created.ok(), `create ${u}`).toBe(true);
  }
  await admin.goto('/users');
  const id = await userIdByUsername(admin, MANAGER_USER);
  managerID = id;
  const pinResp = await admin.request.post(`/api/users/${id}/pin`, { form: { pin: MANAGER_PIN } });
  expect(pinResp.ok(), 'set manager PIN').toBe(true);

  mgrCtx = await browser.newContext({ baseURL: till.url, viewport: { width: 1024, height: 600 } });
  mgr = await mgrCtx.newPage();
  await mgr.emulateMedia({ reducedMotion: 'reduce' });
  await pinLogin(mgr, MANAGER_PIN);
});

test.afterAll(async () => {
  await mgrCtx?.close();
  await adminCtx?.close();
  await till?.stop();
});

for (const vp of [{ w: 1024, h: 600 }, { w: 390, h: 844 }, { w: 360, h: 640 }]) {
  test(`elevation prompt paints above the users record dialog at ${vp.w}x${vp.h}`, async () => {
    await setManagerUserManagement('1');
    await mgr.setViewportSize({ width: vp.w, height: vp.h });
    await mgr.goto('/users');
    const row = mgr.locator('#users-table tr.user-row', { hasText: CASHIER_USER }).first();
    await row.locator('[data-record-edit]').click();
    const dlg = mgr.locator('#user-dialog');
    await expect(dlg).toHaveAttribute('open', '');

    await setManagerUserManagement('0');
    try {
      await dlg.locator('form[data-user-op="pin"] input[name="pin"]').fill('1357');
      const respP = mgr.waitForResponse((r) => r.url().includes('/pin') && r.request().method() === 'POST');
      await dlg.locator('form[data-user-op="pin"] button[type=submit]').click();
      const resp = await respP;
      expect(resp.headers()['x-ut-response'], 'the server asked for a manager PIN').toBe('elevation-prompt');

      const prompt = mgr.locator('#elevation-modal');
      await expect(prompt).toHaveAttribute('open', '');
      await expect(prompt.locator('input[name="override_pin"]')).toBeFocused();
      await expect(dlg).toHaveAttribute('open', '');

      const onTop = await mgr.evaluate(() => {
        const p = document.getElementById('elevation-modal')!;
        const pin = p.querySelector('input[name="override_pin"]') as HTMLElement;
        const hit = (el: HTMLElement) => {
          const r = el.getBoundingClientRect();
          const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
          return !!at && p.contains(at);
        };
        return { box: hit(p), pin: hit(pin), z: getComputedStyle(p).zIndex };
      });
      expect(onTop, 'elevation prompt is the topmost element').toMatchObject({ box: true, pin: true });

      // ut-docs#8130: the record dialog's head row (connection chip, Lock,
      // exit) stands in for the status bar it covers; the prompt must leave
      // it clear (box check at phone width only: at 1024 the centred
      // prompt sits between the head's edge controls) and those controls must
      // stay the hit targets.
      const head = await mgr.evaluate(() => {
        const p = document.getElementById('elevation-modal')!.getBoundingClientRect();
        const h = document.querySelector('#user-dialog .record-dialog-head') as HTMLElement;
        const hr = h.getBoundingClientRect();
        const out: Record<string, unknown> = {
          clear: innerWidth > 480 || p.bottom <= hr.top || p.top >= hr.bottom || p.right <= hr.left || p.left >= hr.right,
        };
        for (const [n, s] of [['lock', '[data-record-dialog-lock] button'], ['exit', '[data-record-dialog-exit]'], ['conn', '.record-dialog-conn']]) {
          const el = document.querySelector('#user-dialog ' + s) as HTMLElement | null;
          if (!el) { out[n] = 'missing'; continue; }
          const r = el.getBoundingClientRect();
          const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
          out[n] = !!at && el.contains(at);
        }
        return out;
      });
      expect(head, 'prompt clear of the dialog head; Lock/exit/status are hit targets').toEqual({ clear: true, lock: true, exit: true, conn: true });

      if (vp.w <= 480) {
        // With the OSK open (A6): the prompt rides above the OSK, the head stays clear,
        // Cancel/Approve are reachable above the OSK.
        await prompt.locator('[data-osk-toggle]').click();
        await expect(mgr.locator('#osk')).toBeVisible();
        await expect.poll(() => mgr.evaluate(() => {
          const p = document.getElementById('elevation-modal')!;
          const pr = p.getBoundingClientRect();
          const hr = document.querySelector('#user-dialog .record-dialog-head')!.getBoundingClientRect();
          const oskTop = document.getElementById('osk')!.getBoundingClientRect().top;
          const ok = (sel: string) => {
            const el = p.querySelector(sel) as HTMLElement;
            el.scrollIntoView({ block: 'nearest' });
            const r = el.getBoundingClientRect();
            const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
            return r.bottom <= oskTop && r.top >= hr.bottom && !!at && el.contains(at);
          };
          return { headClear: pr.top >= hr.bottom, aboveOsk: pr.bottom <= oskTop,
            cancel: ok('[data-action="close-closest"]'), approve: ok('button[type=submit]') };
        })).toEqual({ headClear: true, aboveOsk: true, cancel: true, approve: true });
        await prompt.locator('[data-osk-toggle]').click();
        await expect(mgr.locator('#osk')).toBeHidden();
      }

      await mgr.keyboard.press('Escape');
      await expect(prompt).not.toHaveAttribute('open', '');
      await expect(dlg).toHaveAttribute('open', '');
    } finally {
      await setManagerUserManagement('1');
    }
  });
}
