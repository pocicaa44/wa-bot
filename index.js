const readline = require('readline');
const fs = require('fs');
const {
  default: makeWASocket,
  useMultiFileAuthState,
  DisconnectReason,
  makeCacheableSignalKeyStore,
  Browsers,
  downloadMediaMessage,
  DEFAULT_CONNECTION_CONFIG,
  proto
} = require('@whiskeysockets/baileys');
const sharp = require('sharp');
const {
  config,
  logger,
  ensureDirSync,
  unwrapMessage,
  extractQuotedKey,
  addStickerMetadata
} = require('./lib/config');
const {
  parseVStickerCommand,
  handleVSticker,
  handleStaticStickerFromVideo
} = require('./lib/videoSticker');
const {
  initSeenJids,
  flushSeenJids,
  recordIncomingMessage,
  recordOutgoingMessage,
  archiveChat,
  flushPendingHygiene,
  ensureAppStateKey,
  cancelAppStateSync,
  startCleanupScheduler,
  stopCleanupScheduler,
  resetAppStateWarning
} = require('./lib/chatHygiene');

ensureDirSync(config.tmpDir);

const HELP_MESSAGE = [
  '*WHATSAPP STICKER BOT*',
  '─────────────────────',
  'Ubah gambar dan video menjadi stiker WhatsApp secara otomatis.',
  '',
  '*PERINTAH UTAMA*',
  '• */sticker* (atau */stiker*)',
  '  Kirim atau balas gambar untuk stiker statis, atau balas video untuk stiker dari frame pertama.',
  '',
  '• */vsticker* `[detik]`',
  '  Balas video/GIF untuk stiker bergerak.',
  '  _Durasi: 1-10 detik (default 10 detik), maks 16 MB._',
  '',
  '*UTILITAS*',
  '• */help* — Tampilkan menu bantuan ini.',
  '• */status* — Cek status kesiapan bot.'
].join('\n');

const FALLBACK_MESSAGE = 'Maaf saya tidak mengerti, gunakan `/help` untuk melihat bantuan.';

let chosenAuthMethod = config.authMethod;
let chosenPhoneNumber = '';
let pairingRequested = false;
let reconnectAttempts = 0;
let isCleaned = false;
let activeSock = null;
let saveCredsFn = null;

function createRetryCache(ttlMs = 60 * 60 * 1000) {
  const store = new Map();
  return {
    get(key) {
      const entry = store.get(key);
      if (!entry) return undefined;
      if (Date.now() > entry.expiresAt) {
        store.delete(key);
        return undefined;
      }
      return entry.value;
    },
    set(key, value) {
      store.set(key, { value, expiresAt: Date.now() + ttlMs });
    },
    del(key) {
      store.delete(key);
    },
    flushAll() {
      store.clear();
    }
  };
}

const msgRetryCounterCache = createRetryCache();

function createResilientSignalRepository(auth, maxFailures = 3) {
  const repo = DEFAULT_CONNECTION_CONFIG.makeSignalRepository(auth);
  const failures = new Map();

  return {
    ...repo,
    async decryptMessage(params) {
      const addr = repo.jidToSignalProtocolAddress(params.jid);
      try {
        const result = await repo.decryptMessage(params);
        failures.delete(addr);
        return result;
      } catch (err) {
        const count = (failures.get(addr) || 0) + 1;
        if (count >= maxFailures) {
          failures.delete(addr);
          await auth.keys.set({ session: { [addr]: null } }).catch(() => {});
          console.warn(`[Signal] Reset sesi korup untuk ${addr} setelah ${count}x gagal dekripsi.`);
        } else {
          failures.set(addr, count);
        }
        throw err;
      }
    }
  };
}

const jidQueues = new Map();
const activeJids = new Set();
let activeWorkers = 0;
const pendingJids = [];
const processedTimestamps = [];

function checkRateLimit() {
  const now = Date.now();
  const windowStart = now - 60000;
  while (processedTimestamps.length > 0 && processedTimestamps[0] <= windowStart) {
    processedTimestamps.shift();
  }
  if (processedTimestamps.length >= config.maxChatsPerMinute) {
    return false;
  }
  processedTimestamps.push(now);
  return true;
}

function enqueueMessage(sock, msg) {
  const jid = msg?.key?.remoteJid;
  if (!jid) return;

  let queue = jidQueues.get(jid);
  if (!queue) {
    queue = [];
    jidQueues.set(jid, queue);
  }
  queue.push(msg);

  if (!activeJids.has(jid) && !pendingJids.includes(jid)) {
    pendingJids.push(jid);
  }
  drainScheduler(sock);
}

function drainScheduler(sock) {
  while (activeWorkers < config.maxConcurrentChats && pendingJids.length > 0) {
    const jid = pendingJids.shift();
    if (!jid || activeJids.has(jid)) continue;

    activeJids.add(jid);
    activeWorkers++;
    void processJidQueue(sock, jid);
  }
}

async function processJidQueue(sock, jid) {
  try {
    const queue = jidQueues.get(jid);
    while (queue && queue.length > 0) {
      const msg = queue.shift();
      try {
        await handleMessage(sock, msg);
      } catch (err) {
        console.error(`[Queue] Error handling message for ${jid}:`, err.message);
      }
    }
  } finally {
    const remaining = jidQueues.get(jid);
    if (!remaining || remaining.length === 0) {
      jidQueues.delete(jid);
    } else if (!pendingJids.includes(jid)) {
      pendingJids.push(jid);
    }
    activeJids.delete(jid);
    activeWorkers--;
    drainScheduler(sock);
  }
}

async function setPresenceSafe(sock, jid, state) {
  try {
    await sock.sendPresenceUpdate(state, jid);
  } catch {
    // non-fatal
  }
}

async function sendTrackedReply(sock, jid, content, quotedMsg) {
  const sent = await sock.sendMessage(jid, content, quotedMsg ? { quoted: quotedMsg } : undefined);
  if (sent) recordOutgoingMessage(jid, sent);
  return sent;
}

async function convertToSticker(buffer) {
  const webpBuffer = await sharp(buffer)
    .rotate()
    .resize(config.stickerSize, config.stickerSize, { fit: 'fill' })
    .webp({ quality: config.stickerQuality })
    .toBuffer();

  return addStickerMetadata(webpBuffer);
}

async function handleVStickerCommand(sock, msg, jid, rawText, content, quotedContent) {
  const parsed = parseVStickerCommand(rawText);
  if (!parsed.valid) {
    return sendTrackedReply(sock, jid, { text: parsed.error }, msg);
  }

  const quotedMedia = quotedContent || (content.videoMessage || content.imageMessage ? content : null);
  const sent = await handleVSticker(sock, msg, jid, quotedMedia, parsed.duration, parsed.warning);
  if (sent) recordOutgoingMessage(jid, sent);
  return sent;
}

async function handleImageSticker(sock, msg, jid, content, quotedContent, quotedKey) {
  const downloadTarget = content.imageMessage
    ? { key: msg.key, message: { imageMessage: content.imageMessage } }
    : {
        key: {
          remoteJid: jid,
          id: quotedKey?.id,
          participant: quotedKey?.participant
        },
        message: { imageMessage: quotedContent.imageMessage }
      };

  try {
    const buffer = await downloadMediaMessage(
      downloadTarget,
      'buffer',
      {},
      { logger, reuploadRequest: sock.updateMediaMessage }
    );
    const sticker = await convertToSticker(buffer);
    return await sendTrackedReply(sock, jid, { sticker });
  } catch (err) {
    console.error('Failed to create sticker:', err.message);
    try {
      return await sendTrackedReply(sock, jid, { text: 'failed' }, msg);
    } catch (sendErr) {
      console.error('Failed to send error notification:', sendErr.message);
      return null;
    }
  }
}

async function handleStickerCommand(sock, msg, jid, content, quotedContent, quotedKey) {
  const targetVideoMsg = quotedContent?.videoMessage || content.videoMessage;
  if (targetVideoMsg) {
    const mediaScope = quotedContent || (content.videoMessage ? content : null);
    const sent = await handleStaticStickerFromVideo(sock, msg, jid, mediaScope);
    if (sent) recordOutgoingMessage(jid, sent);
    return sent;
  }

  const targetImageMsg = content.imageMessage || quotedContent?.imageMessage;
  if (targetImageMsg) {
    return handleImageSticker(sock, msg, jid, content, quotedContent, quotedKey);
  }

  return sendTrackedReply(
    sock,
    jid,
    { text: 'Balas sebuah video atau gambar dengan perintah ini.' },
    msg
  );
}

async function handleMessage(sock, msg) {
  if (!msg.message || msg.key.fromMe) return;

  const jid = msg.key.remoteJid;
  if (!jid || jid.endsWith('@g.us') || jid === 'status@broadcast' || jid.endsWith('@broadcast')) {
    return;
  }

  const needsArchive = recordIncomingMessage(jid, msg);
  if (needsArchive) {
    void archiveChat(sock, jid, msg);
  }

  const content = unwrapMessage(msg.message);
  if (!content) return;

  if (!checkRateLimit()) {
    console.log(`[RateLimit] Batas ${config.maxChatsPerMinute} chat/menit tercapai. Pesan ${msg.key.id} diabaikan.`);
    return;
  }

  void sock.readMessages([msg.key]).catch(() => {});

  const rawText =
    content.conversation ||
    content.extendedTextMessage?.text ||
    content.imageMessage?.caption ||
    content.videoMessage?.caption ||
    '';
  const text = rawText.trim().toLowerCase();

  const isVSticker = text.startsWith('/vsticker');
  const isSticker = text === '/sticker' || text === '/stiker';
  const isHelp = text === '/help';
  const isStatus = text === '/status';
  const isCommand = isVSticker || isSticker || isHelp || isStatus;

  const quotedContent = unwrapMessage(content.extendedTextMessage?.contextInfo?.quotedMessage);
  const quotedKey = extractQuotedKey(msg, jid, sock.user?.id);

  if (isCommand) {
    void setPresenceSafe(sock, jid, 'composing');
  }

  try {
    if (isVSticker) {
      await handleVStickerCommand(sock, msg, jid, rawText, content, quotedContent);
    } else if (isSticker) {
      await handleStickerCommand(sock, msg, jid, content, quotedContent, quotedKey);
    } else if (isHelp) {
      await sendTrackedReply(sock, jid, { text: HELP_MESSAGE }, msg);
    } else if (isStatus) {
      await sendTrackedReply(sock, jid, { text: 'ready' }, msg);
    } else if (content.imageMessage) {
      await sendTrackedReply(
        sock,
        jid,
        { text: 'Kirim gambar dengan caption /sticker untuk membuat stiker, atau gunakan /help untuk melihat bantuan.' },
        msg
      );
    } else if (rawText) {
      await sendTrackedReply(sock, jid, { text: FALLBACK_MESSAGE }, msg);
    }
  } finally {
    if (isCommand) {
      void setPresenceSafe(sock, jid, 'paused');
    }
  }
}

function prompt(questionText) {
  const rl = readline.createInterface({ input: process.stdin, output: process.stdout });
  return new Promise((resolve) => {
    rl.question(questionText, (ans) => {
      rl.close();
      resolve(ans.trim());
    });
  });
}

async function selectAuthMethod() {
  if (chosenAuthMethod) return chosenAuthMethod;
  const choice = await prompt('Link device via [1] QR Code (default) or [2] Pairing Code: ');
  chosenAuthMethod = choice === '2' ? 'pairing' : 'qr';
  return chosenAuthMethod;
}

async function getPhoneNumber() {
  if (chosenPhoneNumber) return chosenPhoneNumber;
  if (config.phoneNumber) {
    chosenPhoneNumber = config.phoneNumber;
    return chosenPhoneNumber;
  }

  const raw = await prompt('Enter WhatsApp phone number with country code (e.g. 628123456789): ');
  let clean = raw.replace(/[^0-9]/g, '');
  if (clean.startsWith('0')) {
    clean = '62' + clean.slice(1);
  }
  chosenPhoneNumber = clean;
  return chosenPhoneNumber;
}

async function startBot() {
  if (!isCleaned && (process.argv.includes('--clean') || process.argv.includes('--reset'))) {
    isCleaned = true;
    if (fs.existsSync(config.sessionDir)) {
      fs.rmSync(config.sessionDir, { recursive: true, force: true });
      console.log(`[Auth] Direktori sesi ${config.sessionDir} berhasil dibersihkan.`);
    }
  }

  const { state, saveCreds } = await useMultiFileAuthState(config.sessionDir);
  saveCredsFn = saveCreds;

  if (!state.creds.me?.id && state.creds.signalIdentities?.[0]?.identifier?.name) {
    state.creds.me = { id: state.creds.signalIdentities[0].identifier.name };
    await saveCreds();
  }

  const isLinked = Boolean(state.creds.registered || state.creds.account);
  if (!isLinked) {
    if (state.creds.me && !state.creds.account && !state.creds.registered) {
      delete state.creds.me;
      delete state.creds.pairingCode;
      await saveCreds();
    }
    if (!chosenAuthMethod) await selectAuthMethod();
    if (chosenAuthMethod === 'pairing' && !chosenPhoneNumber) await getPhoneNumber();
  }

  const sock = makeWASocket({
    auth: {
      creds: state.creds,
      keys: makeCacheableSignalKeyStore(state.keys, logger)
    },
    browser: Browsers.ubuntu('Chrome'),
    keepAliveIntervalMs: 30000,
    logger,
    msgRetryCounterCache,
    makeSignalRepository: createResilientSignalRepository,
    generateHighQualityLinkPreview: false,
    syncFullHistory: false,
    shouldSyncHistoryMessage: ({ syncType }) => syncType !== proto.HistorySync.HistorySyncType.FULL,
    markOnlineOnConnect: false,
    connectTimeoutMs: 60000,
    defaultQueryTimeoutMs: 60000
  });
  activeSock = sock;

  sock.ev.on('creds.update', (update) => {
    Object.assign(state.creds, update);
    saveCreds();
    if (update.myAppStateKeyId) {
      resetAppStateWarning();
      console.log('[Privacy] myAppStateKeyId tersinkronisasi.');
      void flushPendingHygiene(sock);
    }
  });

  sock.ev.on('connection.update', async ({ connection, lastDisconnect, qr }) => {
    if (qr && !isLinked) {
      if (chosenAuthMethod === 'qr') {
        const qrcode = require('qrcode-terminal');
        console.log('Scan QR berikut dengan WhatsApp:');
        qrcode.generate(qr, { small: true });
      } else if (chosenAuthMethod === 'pairing' && chosenPhoneNumber && !pairingRequested) {
        pairingRequested = true;
        try {
          const code = await sock.requestPairingCode(chosenPhoneNumber);
          const formatted = code?.match(/.{1,4}/g)?.join('-') || code;
          console.log(`Pairing code: ${formatted}`);
        } catch (err) {
          console.error('Failed to request pairing code:', err.message);
          pairingRequested = false;
        }
      }
    }

    if (connection === 'close') {
      pairingRequested = false;
      cancelAppStateSync();
      stopCleanupScheduler();

      const statusCode = lastDisconnect?.error?.output?.statusCode;
      const shouldReconnect = statusCode !== DisconnectReason.loggedOut;
      console.log(`Connection closed (status: ${statusCode}). Reconnecting: ${shouldReconnect}`);

      if (shouldReconnect) {
        const delay = Math.min(Math.max(5000 * reconnectAttempts, 5000), 60000);
        setTimeout(() => {
          reconnectAttempts++;
          startBot();
        }, delay);
      } else {
        console.log('Logged out. Perlu pairing ulang.');
      }
    } else if (connection === 'open') {
      pairingRequested = false;
      reconnectAttempts = 0;
      console.log('Bot connected successfully.');

      await initSeenJids();
      void ensureAppStateKey(sock, state, saveCreds);
      startCleanupScheduler(sock);
    }
  });

  sock.ev.on('messages.upsert', ({ messages, type }) => {
    if (type !== 'notify') return;
    for (const msg of messages) {
      enqueueMessage(sock, msg);
    }
  });
}

async function shutdown(signal) {
  console.log(`Shutting down (${signal})...`);
  cancelAppStateSync();
  stopCleanupScheduler();
  try {
    activeSock?.end();
  } catch {
    // non-fatal
  }
  if (typeof saveCredsFn === 'function') {
    await saveCredsFn().catch(() => {});
  }
  await flushSeenJids();
  process.exit(0);
}

process.on('SIGINT', () => { void shutdown('SIGINT'); });
process.on('SIGTERM', () => { void shutdown('SIGTERM'); });

process.on('uncaughtException', (err) => {
  console.error('Uncaught exception:', err.message);
});

process.on('unhandledRejection', (err) => {
  console.error('Unhandled rejection:', err?.message || err);
});

startBot().catch((err) => {
  console.error('Fatal initialization error:', err.message);
});
