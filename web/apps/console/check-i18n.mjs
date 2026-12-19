import ts from "typescript";
import { readFileSync } from "node:fs";
import assert from "node:assert/strict";
const ast = ts.createSourceFile(
    "i18n.ts",
    readFileSync("i18n.ts", "utf8"),
    ts.ScriptTarget.Latest,
);
const keys = new Set();
function visit(node) {
    if (ts.isPropertyAssignment(node) && ts.isStringLiteral(node.initializer)) {
        const key = node.name.text;
        assert(
            !keys.has(key) &&
                node.initializer.text.trim() &&
                !/[一-龥]/.test(node.initializer.text),
            key,
        );
        keys.add(key);
    }
    ts.forEachChild(node, visit);
}
visit(ast);
for (const file of [
    "Console.vue",
    "Standard.vue",
    "ContractImpact.vue",
    "Notices.vue",
]) {
    const source = readFileSync(file, "utf8");
    for (const [, key] of source.matchAll(/\bt\(["']([^"']+)["']\)/g))
        assert(keys.has(key), key);
    for (const [text] of source.matchAll(/[一-龥]+/g))
        assert(
            text === "中文" || [...keys].some((k) => k.includes(text)),
            text,
        );
}
console.log(keys.size, "zh-CN / en-US messages verified");
