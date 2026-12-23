// Fails if the suite has another result than expected.
import { readFileSync } from "node:fs";

// docs/standards.md explains each of these.
const known = ["binary/blob-copy-not-found"];

const { results, summary } = JSON.parse(readFileSync(process.argv[2], "utf8"));
const failed = results.filter((r) => r.status === "fail").map((r) => r.testId);
const skipped = results.filter((r) => r.status === "skip").map((r) => r.testId);
const wrong = failed.filter((id) => !known.includes(id));
const fixed = known.filter((id) => !failed.includes(id));

console.log(`${summary.passed} passed, ${failed.length} failed, ${skipped.length} skipped`);
if (skipped.length > 0) console.log(`skipped: ${skipped.join(", ")}`);
if (wrong.length > 0) console.log(`unexpected failures: ${wrong.join(", ")}`);
if (fixed.length > 0) console.log(`no longer fails, so remove it from the list: ${fixed.join(", ")}`);
// Without these a broken run would look like a good one.
const ran = summary.passed >= 290;
if (!ran) console.log("too few tests ran");
process.exit(wrong.length > 0 || fixed.length > 0 || !ran ? 1 : 0);
