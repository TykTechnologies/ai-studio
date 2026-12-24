// Approves a device sign-in on Studio's approval page as a user would:
// arrives signed out with the code in the URL, signs in, checks the page and
// allows. Run by the harness (stack_test.go); screenshots go to argv[2]*.png.
const { chromium } = require('playwright');

(async () => {
  const { SIGNIN_URL, SIGNIN_EMAIL, SIGNIN_PASSWORD } = process.env;
  const shot = (page, name) => page.screenshot({ path: `${process.argv[2]}-${name}.png` });
  const browser = await chromium.launch();
  // The front's certificate is a throwaway one.
  const page = await (await browser.newContext({ ignoreHTTPSErrors: true })).newPage();
  try {
    await page.goto(SIGNIN_URL);
    await page.locator('input[type="email"], input[name="email"]').first().fill(SIGNIN_EMAIL);
    await page.locator('input[type="password"]').first().fill(SIGNIN_PASSWORD);
    await shot(page, '1-login');
    await page.keyboard.press('Enter');
    await page.getByRole('heading', { name: 'Authorize device' }).waitFor();
    const client = await page.getByTestId('device-client').innerText();
    await shot(page, '2-authorize');
    await page.getByRole('button', { name: 'Allow' }).click();
    await page.getByRole('heading', { name: 'Device connected' }).waitFor();
    await shot(page, '3-connected');
    console.log(client.replace(/\s*\n\s*/g, '; '));
  } catch (err) {
    await shot(page, 'failed');
    throw err;
  } finally {
    await browser.close();
  }
})().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
