// Long-lived line-protocol signer for ApeX Omni event-contract orders (zkLink MuSig).
//
// stdin  : one JSON object per line
//            {"id":1,"op":"sign","l1Sig":"0x..","preimage":"<user>+<clientOrderId>+<contractId>+<period>+<direction>+<amount>+<accountId>"}
//            {"id":2,"op":"pubkey","l1Sig":"0x.."}
// stdout : one JSON object per line
//            {"id":1,"ok":true,"signature":"0x..."}
//            {"id":1,"ok":false,"error":"..."}
//
// The zkLink signer wasm + glue are taken from the ApeX web bundle
// (zklink-sdk-web_bg.wasm, webpack module 39993). The signature is the same
// one the web page computes with signWithMusig(): keccak256(preimage) ->
// reduced into the field -> signMusig(utf8(reducedHex)).

import fs from 'node:fs';
import path from 'node:path';
import readline from 'node:readline';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

// ---------- zkLink signer wasm ----------
const glueSrc = fs.readFileSync(path.join(__dirname, 'glue-module.js'), 'utf8');
const arrow = glueSrc.replace(/^39993:/, '').replace(/,\s*$/, '');
const moduleFn = new Function('return (' + arrow + ')')();
const req = (id) => {
  if (id === 56088) return 'file:///zklink-sdk-web_bg.wasm';
  throw new Error('unexpected webpack require ' + id);
};
req.d = (exp, defs) => {
  for (const k of Object.keys(defs)) Object.defineProperty(exp, k, { get: defs[k], enumerable: true });
};
req.U = URL;
const mod = { exports: {} };
moduleFn(mod, mod.exports, req);
const glue = mod.exports;
await glue.Ay(new Uint8Array(fs.readFileSync(path.join(__dirname, 'zklink-sdk-web_bg.wasm'))));

// ---------- keccak256 (not SHA3-256); same implementation as the RE helper ----------
const MASK = (1n << 64n) - 1n;
const ROT = [
  [0, 36, 3, 41, 18],
  [1, 44, 10, 45, 2],
  [62, 6, 43, 15, 61],
  [28, 55, 25, 21, 56],
  [27, 20, 39, 8, 14],
];
const RC = [
  0x0000000000000001n, 0x0000000000008082n, 0x800000000000808an, 0x8000000080008000n,
  0x000000000000808bn, 0x0000000080000001n, 0x8000000080008081n, 0x8000000000008009n,
  0x000000000000008an, 0x0000000000000088n, 0x0000000080008009n, 0x000000008000000an,
  0x000000008000808bn, 0x800000000000008bn, 0x8000000000008089n, 0x8000000000008003n,
  0x8000000000008002n, 0x8000000000000080n, 0x000000000000800an, 0x800000008000000an,
  0x8000000080008081n, 0x8000000000008080n, 0x0000000080000001n, 0x8000000080008008n,
];
function rotl(x, n) {
  if (n === 0) return x;
  return ((x << BigInt(n)) | (x >> (64n - BigInt(n)))) & MASK;
}
function keccakF(A) {
  for (let round = 0; round < 24; round++) {
    const C = new Array(5);
    const D = new Array(5);
    for (let x = 0; x < 5; x++) C[x] = A[x] ^ A[x + 5] ^ A[x + 10] ^ A[x + 15] ^ A[x + 20];
    for (let x = 0; x < 5; x++) D[x] = C[(x + 4) % 5] ^ rotl(C[(x + 1) % 5], 1);
    for (let i = 0; i < 25; i++) A[i] ^= D[i % 5];
    const B = new Array(25).fill(0n);
    for (let x = 0; x < 5; x++) {
      for (let y = 0; y < 5; y++) B[y + 5 * ((2 * x + 3 * y) % 5)] = rotl(A[x + 5 * y], ROT[x][y]);
    }
    for (let y = 0; y < 5; y++) {
      for (let x = 0; x < 5; x++) {
        A[x + 5 * y] = B[x + 5 * y] ^ (~B[((x + 1) % 5) + 5 * y] & B[((x + 2) % 5) + 5 * y]);
      }
    }
    A[0] ^= RC[round];
  }
}
function keccak256(input) {
  const bytes = Buffer.isBuffer(input) ? input : Buffer.from(input);
  const rate = 136;
  const padLen = Math.ceil((bytes.length + 1) / rate) * rate;
  const padded = Buffer.alloc(padLen);
  bytes.copy(padded);
  padded[bytes.length] ^= 0x01;
  padded[padded.length - 1] ^= 0x80;
  const state = new Array(25).fill(0n);
  for (let off = 0; off < padded.length; off += rate) {
    for (let i = 0; i < rate / 8; i++) state[i] ^= padded.readBigUInt64LE(off + i * 8);
    keccakF(state);
  }
  const out = Buffer.alloc(32);
  for (let i = 0; i < 4; i++) out.writeBigUInt64LE(state[i], i * 8);
  return '0x' + out.toString('hex');
}

const FIELD_MODULUS = 3618502788666131213697322783095070105526743751716087489154079457884512865583n;

// signers cached per l1Sig (init derives the L2 private key, ~10-20 ms once)
const signers = new Map();
function signerFor(l1Sig) {
  const key = String(l1Sig || '').toLowerCase();
  if (signers.has(key)) return signers.get(key);
  const s = glue.$s({});
  const p = Promise.resolve(s.initZklinkSigner(l1Sig)).then(() => s);
  signers.set(key, p);
  p.catch(() => signers.delete(key));
  return p;
}

async function signMusig(l1Sig, preimage) {
  const signer = await signerFor(l1Sig);
  const keccakHex = keccak256(Buffer.from(String(preimage), 'utf8')).slice(2);
  const reducedHex = (BigInt('0x' + keccakHex) % FIELD_MODULUS).toString(16);
  const sig = signer.signMusig(new Uint8Array(Buffer.from(reducedHex, 'utf8')));
  return String(sig.signature());
}

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
const write = (obj) => process.stdout.write(JSON.stringify(obj) + '\n');

rl.on('line', async (line) => {
  const text = line.trim();
  if (!text) return;
  let m;
  try {
    m = JSON.parse(text);
  } catch {
    write({ id: null, ok: false, error: 'invalid json' });
    return;
  }
  try {
    if (m.op === 'pubkey') {
      const signer = await signerFor(m.l1Sig);
      write({ id: m.id, ok: true, pubkey: String(signer.getPubkey()) });
      return;
    }
    if (m.op === 'sign' || (m.op === undefined && m.preimage !== undefined)) {
      write({ id: m.id, ok: true, signature: await signMusig(m.l1Sig, m.preimage) });
      return;
    }
    write({ id: m.id, ok: false, error: 'unknown op' });
  } catch (e) {
    write({ id: m.id, ok: false, error: String((e && e.message) || e) });
  }
});

process.stderr.write('apex sign-helper ready\n');
