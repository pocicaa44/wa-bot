const fsp = require('fs').promises;
const {
  ALL_WA_PATCH_NAMES,
  S_WHATSAPP_NET,
  extractSyncdPatches,
  jidNormalizedUser,
  proto
} = require('@whiskeysockets/baileys');
const { config, sleep, getRandomDelay, ensureDirSync } = require('./config');

const SAVE_DEBOUNCE_MS = 1000;
const INITIAL_SYNC_GRACE_MS = 8000;
const APP_STATE_RETRY_DELAYS_MS = [10000];

let chatState = new Map();
const pendingArchives = new Map();
let warnedAboutAppState = false;
let activeSyncSession = 0;
let cleanupTimer = null;
let saveTimer = null;
let saveInFlight = null;
let dirty = false;

function isExcludedJid(jid) {
  if (!jid || typeof jid !== 'string') return true;
  return jid.endsWith('@g.us') || jid === 'status@broadcast' || jid.endsWith('@broadcast');
}

function normalizeEntry(raw) {
  if (typeof raw === 'number') {
    return {
      firstSeen: raw,
      lastActivity: raw,
      lastClearedAt: 0,
      archived: false,
      lastMessage: null
    };
  }
  if (!raw || typeof raw !== 'object') return null;

  const now = Date.now();
  return {
    firstSeen: Number(raw.firstSeen) || now,
    lastActivity: Number(raw.lastActivity) || Number(raw.firstSeen) || now,
    lastClearedAt: Number(raw.lastClearedAt) || 0,
    archived: Boolean(raw.archived),
    lastMessage: raw.lastMessage || null
  };
}

function toUnixSeconds(ts) {
  if (typeof ts === 'number' && Number.isFinite(ts) && ts > 0) return ts;
  if (ts && typeof ts === 'object') {
    if (typeof ts.toNumber === 'function') return ts.toNumber();
    if (typeof ts.low === 'number') return ts.low >>> 0;
  }
  const num = Number(ts);
  return Number.isFinite(num) && num > 0 ? num : Math.floor(Date.now() / 1000);
}

function compactMessageRef(jid, msg) {
  const key = msg?.key;
  if (!key?.id) return null;

  return {
    key: {
      remoteJid: key.remoteJid || jid,
      id: key.id,
      fromMe: Boolean(key.fromMe),
      ...(key.participant ? { participant: key.participant } : {})
    },
    messageTimestamp: toUnixSeconds(msg.messageTimestamp)
  };
}

async function hasAppStateKey(sock, { silent = false } = {}) {
  const keyId = sock?.authState?.creds?.myAppStateKeyId;
  if (!keyId) {
    if (!silent && !warnedAboutAppState) {
      console.log('[Privacy] Menunggu sinkronisasi myAppStateKeyId; aksi hygiene ditunda sementara.');
      warnedAboutAppState = true;
    }
    return false;
  }

  if (typeof sock?.authState?.keys?.get === 'function') {
    try {
      const stored = await sock.authState.keys.get('app-state-sync-key', [keyId]);
      if (!stored?.[keyId]) return false;
    } catch {
      return false;
    }
  }

  return true;
}

async function writeStateFile() {
  if (!dirty) return;
  dirty = false;

  ensureDirSync(config.dataDir);
  const tmpPath = `${config.seenJidsFile}.tmp`;
  const serialized = JSON.stringify(Object.fromEntries(chatState));
  await fsp.writeFile(tmpPath, serialized, 'utf8');
  await fsp.rename(tmpPath, config.seenJidsFile);
}

function scheduleSave() {
  dirty = true;
  if (saveTimer) return;

  saveTimer = setTimeout(() => {
    saveTimer = null;
    flushSeenJids().catch((err) => {
      console.error('[Hygiene] Gagal menyimpan state chat:', err.message);
    });
  }, SAVE_DEBOUNCE_MS);
  if (typeof saveTimer.unref === 'function') {
    saveTimer.unref();
  }
}

async function flushSeenJids() {
  if (saveTimer) {
    clearTimeout(saveTimer);
    saveTimer = null;
  }
  if (!dirty && !saveInFlight) return;

  if (saveInFlight) {
    await saveInFlight;
    if (!dirty) return;
  }

  saveInFlight = (async () => {
    while (dirty) {
      await writeStateFile();
    }
  })();

  try {
    await saveInFlight;
  } finally {
    saveInFlight = null;
  }
}

async function initSeenJids() {
  ensureDirSync(config.dataDir);

  try {
    const raw = await fsp.readFile(config.seenJidsFile, 'utf8');
    const parsed = JSON.parse(raw);
    const nextMap = new Map();

    for (const [jid, value] of Object.entries(parsed)) {
      if (isExcludedJid(jid)) continue;
      const entry = normalizeEntry(value);
      if (entry) nextMap.set(jid, entry);
    }
    chatState = nextMap;
  } catch {
    chatState = new Map();
  }

  console.log(`[Hygiene] Loaded ${chatState.size} JID`);
}

function recordIncomingMessage(jid, msg) {
  if (isExcludedJid(jid)) return false;

  const now = Date.now();
  const existing = chatState.get(jid);
  const ref = compactMessageRef(jid, msg);

  if (existing) {
    existing.lastActivity = now;
    if (ref) existing.lastMessage = ref;
  } else {
    chatState.set(jid, {
      firstSeen: now,
      lastActivity: now,
      lastClearedAt: 0,
      archived: false,
      lastMessage: ref
    });
  }

  scheduleSave();
  return !chatState.get(jid).archived;
}

function recordOutgoingMessage(jid, sentMsg) {
  if (isExcludedJid(jid)) return;

  const ref = compactMessageRef(jid, sentMsg);
  if (!ref) return;

  const existing = chatState.get(jid);
  if (existing) {
    existing.lastActivity = Date.now();
    existing.lastMessage = ref;
    scheduleSave();
  }
}

async function archiveChat(sock, jid, lastMsg = null) {
  if (isExcludedJid(jid)) return;
  if (!(await hasAppStateKey(sock))) {
    pendingArchives.set(jid, lastMsg);
    return;
  }

  try {
    const ref = compactMessageRef(jid, lastMsg);
    await sock.chatModify(
      {
        archive: true,
        lastMessages: ref ? [ref] : []
      },
      jid
    );
    const entry = chatState.get(jid);
    if (entry && !entry.archived) {
      entry.archived = true;
      scheduleSave();
    }
  } catch (err) {
    console.warn(`[Hygiene] Gagal arsip chat ${jid}:`, err.message);
  }
}

async function flushPendingHygiene(sock) {
  if (!(await hasAppStateKey(sock, { silent: true }))) return;

  for (const [jid, entry] of chatState.entries()) {
    if (!entry.archived && !pendingArchives.has(jid)) {
      pendingArchives.set(jid, entry.lastMessage);
    }
  }

  if (pendingArchives.size > 0) {
    const entries = Array.from(pendingArchives.entries());
    pendingArchives.clear();
    for (const [jid, lastMsg] of entries) {
      await archiveChat(sock, jid, lastMsg);
    }
  }

  await clearExpiredChats(sock);
}

async function collectRemoteAppStateKeyIds(sock) {
  const result = await sock.query({
    tag: 'iq',
    attrs: {
      to: S_WHATSAPP_NET,
      xmlns: 'w:sync:app:state',
      type: 'set'
    },
    content: [
      {
        tag: 'sync',
        attrs: {},
        content: ALL_WA_PATCH_NAMES.map((name) => ({
          tag: 'collection',
          attrs: {
            name,
            version: '0',
            return_snapshot: 'true'
          }
        }))
      }
    ]
  });

  const decoded = await extractSyncdPatches(result);
  const uniqueKeys = new Map();

  const registerKeyId = (rawId) => {
    if (!rawId) return;
    const buf = Buffer.from(rawId);
    if (buf.length === 0) return;
    const b64 = buf.toString('base64');
    if (!uniqueKeys.has(b64)) {
      uniqueKeys.set(b64, buf);
    }
  };

  for (const collection of Object.values(decoded)) {
    registerKeyId(collection?.snapshot?.keyId?.id);
    for (const patch of collection?.patches || []) {
      registerKeyId(patch?.keyId?.id);
      for (const mutation of patch?.mutations || []) {
        registerKeyId(mutation?.record?.keyId?.id);
      }
    }
  }

  return {
    base64Ids: Array.from(uniqueKeys.keys()),
    rawKeyIds: Array.from(uniqueKeys.values())
  };
}

function cancelAppStateSync() {
  activeSyncSession++;
}

async function ensureAppStateKey(sock, state, saveCreds) {
  const sessionId = ++activeSyncSession;

  if (await hasAppStateKey(sock, { silent: true })) {
    resetAppStateWarning();
    await flushPendingHygiene(sock);
    return true;
  }

  // Wait for the primary phone's automatic initial APP_STATE_SYNC_KEY_SHARE before sending
  // an outgoing peer request, avoiding Signal session races right after socket open.
  await sleep(INITIAL_SYNC_GRACE_MS);

  for (let attempt = 0; attempt <= APP_STATE_RETRY_DELAYS_MS.length; attempt++) {
    if (sessionId !== activeSyncSession) return false;
    if (await hasAppStateKey(sock, { silent: true })) {
      resetAppStateWarning();
      await flushPendingHygiene(sock);
      return true;
    }

    try {
      const { base64Ids, rawKeyIds } = await collectRemoteAppStateKeyIds(sock);
      if (sessionId !== activeSyncSession) return false;

      if (base64Ids.length > 0 && typeof sock.authState?.keys?.get === 'function') {
        const stored = await sock.authState.keys.get('app-state-sync-key', base64Ids);
        const existingId = base64Ids.find((id) => Boolean(stored?.[id]));
        if (existingId) {
          state.creds.myAppStateKeyId = existingId;
          if (typeof saveCreds === 'function') await saveCreds();
          resetAppStateWarning();
          console.log('[Privacy] myAppStateKeyId dipulihkan dari local keystore.');
          await flushPendingHygiene(sock);
          return true;
        }
      }

      if (rawKeyIds.length > 0 && sock.user?.id && typeof sock.relayMessage === 'function') {
        if (attempt === 0) {
          console.log('[Privacy] Meminta sinkronisasi myAppStateKeyId ke perangkat utama...');
        }
        const meJid = jidNormalizedUser(sock.user.id);
        await sock.relayMessage(
          meJid,
          {
            protocolMessage: {
              type: proto.Message.ProtocolMessage.Type.APP_STATE_SYNC_KEY_REQUEST,
              appStateSyncKeyRequest: {
                keyIds: rawKeyIds.map((keyId) => ({ keyId }))
              }
            }
          },
          {
            additionalAttributes: {
              category: 'peer',
              push_priority: 'high_force'
            }
          }
        );
      }
    } catch (err) {
      console.warn('[Privacy] Gagal meminta app state key:', err.message);
    }

    if (attempt < APP_STATE_RETRY_DELAYS_MS.length) {
      await sleep(APP_STATE_RETRY_DELAYS_MS[attempt]);
    }
  }

  return hasAppStateKey(sock);
}

async function clearExpiredChats(sock) {
  if (!(await hasAppStateKey(sock))) return 0;

  const now = Date.now();
  let clearedCount = 0;

  for (const [jid, entry] of chatState.entries()) {
    if (entry.lastClearedAt >= entry.lastActivity) continue;
    if (now - entry.lastActivity < config.chatRetentionMs) continue;

    const lastMsg = entry.lastMessage?.key?.id
      ? {
          key: entry.lastMessage.key,
          messageTimestamp: toUnixSeconds(entry.lastMessage.messageTimestamp)
        }
      : null;

    const lastMessages = lastMsg
      ? [lastMsg]
      : { lastMessageTimestamp: Math.floor(entry.lastActivity / 1000) };

    try {
      await sock.chatModify({ clear: true, lastMessages }, jid);
      entry.lastClearedAt = now;
      clearedCount++;
      await sleep(getRandomDelay(200, 400));
    } catch (err) {
      console.warn(`[Hygiene] Gagal clear chat 24h ${jid}:`, err.message);
    }
  }

  if (clearedCount > 0) {
    scheduleSave();
    console.log(`[Hygiene] Cleared ${clearedCount} chat (>= 24h).`);
  }

  return clearedCount;
}

function stopCleanupScheduler() {
  if (cleanupTimer) {
    clearInterval(cleanupTimer);
    cleanupTimer = null;
  }
}

function startCleanupScheduler(sock) {
  stopCleanupScheduler();

  cleanupTimer = setInterval(() => {
    clearExpiredChats(sock).catch((err) => {
      console.error('[Hygiene] Error periodic 24h cleanup:', err.message);
    });
  }, config.cleanupIntervalMs);

  if (typeof cleanupTimer.unref === 'function') {
    cleanupTimer.unref();
  }
}

function resetAppStateWarning() {
  warnedAboutAppState = false;
}

module.exports = {
  initSeenJids,
  flushSeenJids,
  recordIncomingMessage,
  recordOutgoingMessage,
  archiveChat,
  flushPendingHygiene,
  ensureAppStateKey,
  cancelAppStateSync,
  clearExpiredChats,
  startCleanupScheduler,
  stopCleanupScheduler,
  resetAppStateWarning
};
