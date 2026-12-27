import AxeBuilder from '@axe-core/playwright'
import { expect, type Page, test } from '@playwright/test'

const id = (group: number, n: number) => `0199${group.toString(16).padStart(4, '0')}-0000-7000-8000-${n.toString(16).padStart(12, '0')}`
const CHECKOUT = id(2, 1)
const FAILED = id(16, 1440)

const PAGES: [string, string][] = [
  ['/', 'Shop'],
  [`/scenarios/${CHECKOUT}`, 'Checkout'],
  [`/scenarios/${CHECKOUT}/edit`, 'Edit scenario'],
  ['/scenarios/new', 'New scenario'],
  ['/runs', 'Runs'],
  [`/runs/${FAILED}`, 'Run at'],
  ['/agents', 'Agents'],
  ['/alerts', 'Alerts'],
  ['/settings/keys', 'Settings'],
  ['/settings/secrets', 'Settings'],
  ['/settings/projects', 'Settings'],
  ['/login', 'Sign in'],
]

function watch(page: Page): string[] {
  const errors: string[] = []
  page.on('pageerror', (e) => errors.push(e.message))
  page.on('console', (m) => m.type() === 'error' && !m.text().includes('Failed to load resource') && errors.push(m.text()))
  return errors
}

for (const [path, heading] of PAGES) {
  test(`${path} открывается, помещается и доступен`, async ({ page }) => {
    const errors = watch(page)
    await page.goto(path)
    await expect(page.getByRole('heading', { level: 1 })).toContainText(heading)
    await expect(page.getByText('Loading')).toHaveCount(0)
    await page.waitForTimeout(300)
    for (const theme of ['dark', 'light']) {
      await page.evaluate((t) => (document.documentElement.dataset.theme = t), theme)
      const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze()
      const serious = violations.filter((v) => v.impact === 'serious' || v.impact === 'critical')
      expect(serious.map((v) => `${theme}: ${v.id} ${v.nodes.map((n) => n.target).join(' | ')}`)).toEqual([])
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0)
    expect(errors).toEqual([])
  })
}

test('вход: ошибка, потом нужная страница', async ({ page }) => {
  await page.goto('/runs')
  await page.getByRole('button', { name: 'Sign out' }).click()
  await expect(page).toHaveURL(/\/login/)
  await page.goto('/agents')
  await expect(page).toHaveURL(/\/login/)
  await page.getByLabel('Login').fill('demo')
  await page.getByLabel('Password').fill('wrong')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page.getByRole('alert')).toContainText('Wrong login or password')
  await page.getByLabel('Password').fill('demo')
  await page.getByLabel('Password').press('Enter')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Agents')
})

test('новый сценарий с расписанием', async ({ page }) => {
  await page.goto('/scenarios/new')
  await page.getByRole('button', { name: 'Create scenario' }).click()
  await expect(page.getByText('Give the scenario a name')).toBeVisible()
  await page.getByLabel('Name', { exact: true }).first().fill('Checkout')
  await page.getByLabel('Docker image').fill('canaryguard/canary-http:local')
  await page.getByLabel('Command').fill(`python canary.py --name 'two words'`)
  await page.getByLabel('Longest silence').fill('5 min')
  await page.getByRole('button', { name: 'Create scenario' }).click()
  await expect(page.getByText('Must not be longer than the whole run')).toBeVisible()
  await page.getByLabel('Longest silence').fill('30 s')
  await page.getByLabel('Run', { exact: true }).selectOption('Custom cron')
  await page.getByLabel('Cron').fill('bad')
  await expect(page.getByText('must have 5 fields')).toBeVisible()
  await page.getByLabel('Cron').fill('*/15 * * * *')
  await expect(page.getByText(/^\d\d:\d\d, \d\d:\d\d, \d\d:\d\d$/)).toBeVisible()
  await page.getByRole('button', { name: 'Create scenario' }).click()
  await expect(page.getByRole('alert')).toContainText('already exists')
  await page.getByLabel('Name', { exact: true }).first().fill('Wishlist')
  await page.getByRole('button', { name: 'Create scenario' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Wishlist')
  await expect(page.getByText('Every 15 minutes, cloud')).toBeVisible()

  await page.getByRole('link', { name: 'Edit' }).click()
  await expect(page.getByLabel('Command')).toHaveValue(`python canary.py --name 'two words'`)
  await page.getByRole('button', { name: 'Delete', exact: true }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Delete scenario' }).click()
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Shop')
  await expect(page.getByRole('link', { name: 'Wishlist' })).toHaveCount(0)
})

for (const drops of [false, true]) {
  test(`живой запуск от очереди до итога${drops ? ', связь рвётся' : ''}`, async ({ page }) => {
    if (drops) await page.addInitScript(() => sessionStorage.setItem('mock-drops', '1'))
    await page.goto(`/scenarios/${CHECKOUT}`)
    await page.getByRole('button', { name: 'Run now' }).click()
    await expect(page.getByText('Queued')).toBeVisible()
    await expect(page.locator('.big').getByText('Running')).toBeVisible()
    await expect(page.locator('.lane .live')).toHaveCount(1)
    await expect(page.locator('.big').getByText('Passed')).toBeVisible({ timeout: 20_000 })
    await expect(page.getByText('7 passed')).toBeVisible()
    const lines = page.locator('.log li')
    await expect(lines).toHaveCount(8)
    await expect(lines.last()).toContainText('GET /api/orders/91c2 200')
    await expect(page.getByRole('button', { name: 'Run again' })).toBeVisible()
  })
}

test('ключ с точечными правами виден один раз', async ({ page }) => {
  await page.goto('/settings/keys')
  await page.getByRole('button', { name: 'Agent', exact: true }).click()
  await expect(page.getByLabel('jobs:execute')).toBeChecked()
  await expect(page.getByLabel('runs:read')).not.toBeChecked()
  await page.getByLabel('Name').fill('office')
  await page.getByLabel('Pool').fill('office')
  await page.getByRole('button', { name: 'Create key' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('code')).toContainText('cg_')
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page.getByText('Run jobs in pool office')).toBeVisible()
  await page.getByRole('button', { name: 'Revoke office' }).click()
  await expect(dialog).toContainText('Revoke office?')
  await dialog.getByRole('button', { name: 'Revoke key' }).click()
  await expect(page.getByText('Run jobs in pool office')).toHaveCount(0)
})

test('канал: ошибка сервера, создание, проверка', async ({ page }) => {
  await page.goto('/alerts')
  await page.getByRole('button', { name: 'Add channel' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Name').fill('Night shift')
  await dialog.getByLabel('Bot token').fill('nope')
  await dialog.getByLabel('Chat ID').fill('1')
  await dialog.getByRole('button', { name: 'Add channel' }).click()
  await expect(dialog.getByRole('alert')).toContainText('Bot token must look like')
  await dialog.getByLabel('Send to').selectOption('Webhook')
  await dialog.getByLabel('Address').fill('https://example.com/hook')
  await dialog.getByRole('button', { name: 'Add channel' }).click()
  await expect(dialog).toHaveCount(0)
  await page.getByRole('button', { name: 'Send a test message to Night shift' }).click()
  await expect(page.getByText('Test message sent')).toBeVisible()
  await page.getByRole('button', { name: 'Send a test message to #shop-alerts' }).click()
  await expect(page.getByText('HTTP 404: no_service', { exact: true })).toBeVisible()
})

test('лог на 50 000 строк', async ({ page }) => {
  await page.goto('/runs/big')
  const box = page.getByRole('region', { name: 'Log lines' })
  await expect(box).toContainText('line 0')
  expect(await page.locator('.log li').count()).toBeLessThan(1000)
  await box.evaluate((b) => b.scrollTo(0, b.scrollHeight))
  await expect(box).toContainText('line 49999')
  await box.evaluate((b) => b.scrollTo(0, b.scrollHeight / 2))
  await expect(page.locator('.log li').first()).toBeAttached()
  expect(await page.locator('.log li').count()).toBeLessThan(1000)
})

test('курсор графика с клавиатуры и пальцем', async ({ page, isMobile }) => {
  await page.goto(`/scenarios/${CHECKOUT}`)
  const cursor = page.getByRole('slider')
  await cursor.focus()
  await page.keyboard.press('ArrowLeft')
  const tip = page.locator(isMobile ? '.tip.below' : '.over .tip')
  await expect(tip).toBeVisible()
  await expect(tip).toContainText('p95')
  await expect(tip).toContainText('Failed8')
  await expect(cursor).toHaveAttribute('aria-valuetext', /8 failed/)
})

test('период виден в адресе, и график не пропадает при смене', async ({ page }) => {
  await page.goto(`/scenarios/${CHECKOUT}`)
  const chart = page.getByRole('heading', { name: 'Response time' })
  await expect(chart).toBeVisible()
  await page.getByRole('button', { name: '1 h', exact: true }).click()
  expect(await chart.isVisible()).toBe(true)
  await expect(page).toHaveURL(/window=1h/)
  await page.reload()
  await expect(page.getByRole('button', { name: '1 h', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(chart).toBeVisible()
})

test('тема переживает перезагрузку', async ({ page }) => {
  await page.goto('/')
  const before = await page.evaluate(() => document.documentElement.dataset.theme)
  await page.getByRole('button', { name: /Switch to/ }).click()
  await page.reload()
  expect(await page.evaluate(() => document.documentElement.dataset.theme)).not.toBe(before)
})
