const fs = require('fs');
const path = require('path');
const pino = require('pino');
const WebP = require('node-webpmux');
const { jidNormalizedUser } = require('@whiskeysockets/baileys');

const ROOT_DIR = path.resolve(__dirname, '..');
const DATA_DIR = path.join(ROOT_DIR, 'data');
const TMP_DIR = path.join(ROOT_DIR, 'tmp');

const config = {
  authMethod: process.env.AUTH_METHOD || '',
  phoneNumber: process.env.PHONE_NUMBER || '',
  sessionDir: path.join(ROOT_DIR, 'auth_info'),
  dataDir: DATA_DIR,
  tmpDir: TMP_DIR,
  seenJidsFile: path.join(DATA_DIR, 'seen_jids.json'),
  stickerQuality: 80,
  stickerSize: 512,
  packName: process.env.PACK_NAME || 'sm1',
  packPublisher: process.env.PACK_PUBLISHER || '@imagoodppl',
  maxChatsPerMinute: Number(process.env.MAX_CHATS_PER_MINUTE) || 20,
  maxConcurrentChats: Number(process.env.MAX_CONCURRENT_CHATS) || 4,
  maxVideoBytes: 16 * 1024 * 1024,
  maxStickerBytes: 1024 * 1024,
  chatRetentionMs: (Number(process.env.CHAT_RETENTION_HOURS) || 24) * 60 * 60 * 1000,
  cleanupIntervalMs: (Number(process.env.CLEANUP_INTERVAL_MINUTES) || 30) * 60 * 1000,
  ffmpegPath: process.env.FFMPEG_PATH || (
    fs.existsSync('/data/data/com.termux/files/usr/bin/ffmpeg')
      ? '/data/data/com.termux/files/usr/bin/ffmpeg'
      : 'ffmpeg'
  )
};

const logger = pino({ level: 'silent' });

const WEBP_EXIF_HEADER = Buffer.from([
  0x49, 0x49, 0x2a, 0x00, 0x08, 0x00, 0x00, 0x00,
  0x01, 0x00, 0x41, 0x57, 0x07, 0x00, 0x00, 0x00,
  0x00, 0x00, 0x16, 0x00, 0x00, 0x00
]);

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function getRandomDelay(min, max) {
  return Math.floor(Math.random() * (max - min + 1)) + min;
}

function ensureDirSync(dirPath) {
  if (!fs.existsSync(dirPath)) {
    fs.mkdirSync(dirPath, { recursive: true });
  }
}

function unwrapMessage(msg) {
  let current = msg;
  while (current) {
    const next =
      current.ephemeralMessage?.message ||
      current.viewOnceMessage?.message ||
      current.viewOnceMessageV2?.message ||
      current.documentWithCaptionMessage?.message;
    if (!next) break;
    current = next;
  }
  return current || null;
}

function extractQuotedKey(msg, jid, botUserId) {
  const contextInfo = unwrapMessage(msg?.message)?.extendedTextMessage?.contextInfo;
  if (!contextInfo?.stanzaId) return null;

  const participant = contextInfo.participant;
  const fromMe = Boolean(
    participant &&
    botUserId &&
    jidNormalizedUser(participant) === jidNormalizedUser(botUserId)
  );

  return {
    remoteJid: jid,
    fromMe,
    id: contextInfo.stanzaId,
    participant
  };
}

async function addStickerMetadata(
  webpBuffer,
  packName = config.packName,
  packPublisher = config.packPublisher
) {
  try {
    const payload = Buffer.from(
      JSON.stringify({
        'sticker-pack-name': packName,
        'sticker-pack-publisher': packPublisher
      }),
      'utf-8'
    );
    const exif = Buffer.concat([Buffer.from(WEBP_EXIF_HEADER), payload]);
    exif.writeUIntLE(payload.length, 14, 4);

    const img = new WebP.Image();
    await img.load(webpBuffer);
    img.exif = exif;
    return await img.save(null);
  } catch {
    return webpBuffer;
  }
}

module.exports = {
  config,
  logger,
  sleep,
  getRandomDelay,
  ensureDirSync,
  unwrapMessage,
  extractQuotedKey,
  addStickerMetadata
};
