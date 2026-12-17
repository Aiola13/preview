// Compare l'encodeur QR de l'interface (web/qr.js) à qrencode, module par
// module, pour chaque version de 1 à 15 : même texte, mode octet, correction M,
// même masque. Usage : node tests/ui/qr.mjs
import { execFileSync } from "node:child_process";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import path from "node:path";

const here = path.dirname(fileURLToPath(import.meta.url));
const QR = createRequire(import.meta.url)(path.join(here, "../../internal/daemon/web/qr.js"));
const caps = [14, 26, 42, 62, 84, 106, 122, 152, 180, 213, 251, 287, 331, 362, 412];
let bad = 0, n = 0;
function ref(text, v) {
  // qrencode -t ASCII : '#' pour un module sombre, deux caractères par module, marge de 0.
  const out = execFileSync("qrencode", ["-8", "-l", "M", "-v", String(v), "-m", "0", "-t", "ASCII", "-o", "-"], { input: text }).toString();
  return out.replace(/\n+$/, "").split("\n").map((l) => Array.from({ length: l.length / 2 }, (_, i) => l[2 * i] === "#"));
}
function maskOf(m, size) {
  // Bits de format autour du repère haut gauche : (8, 0..5), (8,7), (8,8), (7,8), (5..0, 8).
  const bits = [];
  for (let i = 0; i <= 5; i++) bits.push(m[i][8]);
  bits.push(m[7][8], m[8][8], m[8][7]);
  for (let i = 9; i < 15; i++) bits.push(m[8][14 - i]);
  let b = 0; bits.forEach((x, i) => { if (x) b |= 1 << i; });
  return ((b ^ 0x5412) >>> 10) & 7;
}
for (let v = 1; v <= 15; v++) {
  for (const len of [caps[v - 1], caps[v - 1] - 3]) {
    const text = Array.from({ length: len }, (_, i) => "Interface=Peer/0aZ+"[(i * 7 + v) % 19]).join("");
    const r = ref(text, v);
    const mine = QR.encode(text, maskOf(r, r.length));
    n++;
    if (mine.version !== v || mine.size !== r.length) { bad++; console.log(`v${v} (${len} o) : version ${mine.version}, taille ${mine.size}/${r.length}`); continue; }
    let diff = 0;
    for (let y = 0; y < r.length; y++) for (let x = 0; x < r.length; x++) if (mine.modules[y][x] !== r[y][x]) diff++;
    if (diff) { bad++; const w = []; for (let y = 0; y < r.length; y++) for (let x = 0; x < r.length; x++) if (mine.modules[y][x] !== r[y][x]) w.push(x + "," + y + (r[y][x] ? "N" : "B")); console.log(`v${v} (${len} o) : ${diff} modules différents : ${w.slice(0, 8).join(" ")}`); }
  }
}
try { QR.encode("x".repeat(413)); bad++; console.log("413 octets : aurait dû être refusé"); } catch (e) { /* attendu */ }
console.log(`${n} QR codes comparés à qrencode, ${bad} problème(s)`);
process.exit(bad ? 1 : 0);
