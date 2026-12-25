import { test, expect } from './fixtures';

test('shows an available release and lets the user install, postpone or opt out', async ({ page, mock }) => {
  mock.update = { ...mock.update, state: 'available', latest_version: '1.1.0' };
  await page.goto('/');
  await page.getByRole('button', { name: 'Updates, needs attention' }).click();
  const dialog = page.getByRole('dialog', { name: 'Updates' });
  await expect(dialog.getByRole('status')).toHaveText('Version 1.1.0 is available.');

  await dialog.getByRole('button', { name: 'Postpone 24 hours' }).click();
  await expect(dialog.getByText(/postponed until/)).toBeVisible();
  await dialog.getByRole('checkbox', { name: 'Install new releases automatically' }).click();
  await expect(dialog.getByRole('checkbox')).not.toBeChecked();
  await dialog.getByRole('button', { name: 'Install now' }).click();
  await expect.poll(() => mock.updateActions).toEqual(['defer', 'pause', 'install']);

  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
});

test('explains a failed update and that the old version keeps running', async ({ page, mock }) => {
  mock.update = { ...mock.update, state: 'failed', latest_version: '1.1.0', error: 'synthetic checksum mismatch' };
  await page.goto('/');
  await page.getByRole('button', { name: 'Updates, needs attention' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Version 1.0.0 keeps running' })).toBeVisible();
  await expect(page.getByRole('alert')).toHaveText('synthetic checksum mismatch');
});

test('gives package users the command and no install button', async ({ page, mock }) => {
  const command = 'To install updates automatically, run once: sudo systemctl enable --now sqnsl-update.timer';
  mock.update = { ...mock.update, state: 'manual', method: 'package', can_install: false, latest_version: '1.1.0', message: command };
  await page.goto('/');
  await page.getByRole('button', { name: 'Updates, needs attention' }).click();
  await expect(page.getByText(command)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Install now' })).toHaveCount(0);
});

test('follows the download and asks for a reload after the daemon switched', async ({ page, mock }) => {
  mock.update = { ...mock.update, state: 'downloading', latest_version: '1.1.0', downloaded_bytes: 1048576, total_bytes: 4194304 };
  await page.goto('/');
  await page.getByRole('button', { name: 'Updates', exact: true }).click();
  await expect(page.getByRole('progressbar', { name: 'Download progress' })).toHaveAttribute('value', '1048576');
  await expect(page.getByText('1.0 MB of 4.0 MB')).toBeVisible();

  mock.update = { ...mock.update, state: 'idle', current_version: '1.1.0' };
  const reload = page.getByRole('button', { name: 'Reload page' });
  await expect(reload).toBeVisible();
  await reload.click();
  await expect(page.getByRole('button', { name: 'Updates', exact: true })).toBeVisible();
});
