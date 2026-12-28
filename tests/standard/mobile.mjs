import { chromium } from "playwright";
import assert from "node:assert/strict";

async function session(role, run) {
    const browser = await chromium.launch({
        executablePath: process.env.CHROMIUM_PATH,
    });
    try {
        const p = await browser.newPage({
            viewport: { width: 390, height: 844 },
        });
        p.setDefaultTimeout(12000);
        const errors = [];
        p.on("pageerror", (e) => errors.push(e.name));
        await p.goto("http://127.0.0.1:19090/#local");
        await p.getByText("English", { exact: true }).click();
        await p.locator("summary").click();
        await p.locator("input").fill(process.env["PILOT_" + role]);
        await p.locator("details button").click();
        await p.locator("nav").waitFor();
        if (process.env.EAC_TEST_SUITE_LINKS === "1") {
            const trigger = p.getByRole("button", { name: "Switch platform" });
            await trigger.click();
            const dialog = p.getByRole("dialog", { name: "Switch platform" });
            await dialog.waitFor();
            assert.equal(await dialog.locator("a").count(), 4);
            assert(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth));
            await p.keyboard.press("Escape");
            await dialog.waitFor({ state: "detached" });
            assert(await trigger.evaluate((el) => el === document.activeElement));
        }
        p.on("dialog", (dialog) => dialog.accept());
        await run(p);
        assert.deepEqual(errors, []);
        assert.ok(
            await p.evaluate(
                () => document.documentElement.scrollWidth <= innerWidth + 1,
            ),
            "horizontal overflow",
        );
    } finally {
        await browser.close();
    }
}
export async function approve(id, expiresAt) {
    await session("REVIEWER", async (p) => {
        await p.getByRole("button", { name: "Approvals & jobs" }).click();
        const card = p.locator("article").filter({ hasText: id });
        await card.getByText("Controlled change", { exact: false }).waitFor();
        const button = card.getByRole("button", {
            name: "Approve",
            exact: true,
        });
        await p.context().setOffline(true);
        await button.click();
        await p.getByText("Online connection required").waitFor();
        if (expiresAt) {
            assert.ok(
                Date.now() < expiresAt,
                "approval expired before disconnect",
            );
            await new Promise((resolve) =>
                setTimeout(resolve, expiresAt - Date.now() + 250),
            );
        }
        await p.context().setOffline(false);
        if (expiresAt) {
            await button.click();
            await p.getByText("Expired. Refresh the list.").waitFor();
            return;
        }
        const sent = p.waitForResponse((r) =>
            r.url().endsWith("/admin/v1/decisions"),
        );
        await button.click();
        assert.equal((await sent).status(), 200);
        await p.getByText("Saved", { exact: true }).waitFor();
    });
}
export async function freeze(instance) {
    await session("OPERATOR", async (p) => {
        await p
            .getByRole("button", { name: "Identities", exact: true })
            .click();
        const card = p.locator("article").filter({ hasText: instance });
        const sent = p.waitForResponse((r) =>
            r.url().endsWith("/admin/v1/commands"),
        );
        await card
            .getByRole("button", { name: "Disable", exact: true })
            .click();
        assert.equal((await sent).status(), 200);
        await p.getByText(/Audit ID/).waitFor();
    });
}

export async function enterprise() {
    await session("OPERATOR", async (page) => {
        await page
            .getByRole("button", { name: "Check regional workers" })
            .click();
        await page.getByText(/branch · Online/).waitFor();
        await page
            .getByRole("button", { name: "Releases", exact: true })
            .click();
        await page.getByLabel("Canary instance").selectOption("pilot-a");
        await page
            .getByRole("button", { name: /Restore stable revision/ })
            .first()
            .waitFor();
    });
    await session("AUTHOR", async (page) => {
        await page
            .getByRole("button", { name: "Systems", exact: true })
            .click();
        await page.getByLabel("Network zone").fill("branch");
        await page
            .getByRole("button", { name: "Releases", exact: true })
            .click();
        await page.getByLabel("Upstream alias (optional)").fill("unregistered");
        await page
            .getByRole("button", {
                name: "Inspect upstream contract",
                exact: true,
            })
            .click();
        await page.locator(".error").waitFor();
        assert.ok(
            await page
                .locator("form button:not([type=button])")
                .first()
                .isDisabled(),
        );
    });
}
