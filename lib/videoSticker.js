const fs = require('fs');
const fsp = require('fs').promises;
const path = require('path');
const { execFile } = require('child_process');
const {
  downloadMediaMessage,
  downloadContentFromMessage
} = require('@whiskeysockets/baileys');
const {
  config,
  logger,
  ensureDirSync,
  unwrapMessage,
  addStickerMetadata
} = require('./config');

ensureDirSync(config.tmpDir);

const activeJidLocks = new Set();

function createUserError(message) {
  const err = new Error(message);
  err.isUserError = true;
  return err;
}

function extractMediaMessage(msg, type) {
  const unwrapped = unwrapMessage(msg);
  if (!unwrapped) return null;

  if (type === 'video') {
    if (unwrapped.videoMessage) return unwrapped.videoMessage;
    if (unwrapped.url && (unwrapped.mimetype?.startsWith('video/') || unwrapped.seconds !== undefined)) {
      return unwrapped;
    }
    return null;
  }

  if (unwrapped.imageMessage) return unwrapped.imageMessage;
  if (unwrapped.url && unwrapped.mimetype?.startsWith('image/')) {
    return unwrapped;
  }
  return null;
}

function runExecFile(command, args, timeoutMs) {
  return new Promise((resolve, reject) => {
    execFile(
      command,
      args,
      { timeout: timeoutMs, maxBuffer: 10 * 1024 * 1024 },
      (error, stdout, stderr) => {
        if (!error) return resolve({ stdout, stderr });
        if (error.code === 'ENOENT') {
          return reject(createUserError('FFmpeg tidak ditemukan di sistem. Install ffmpeg atau atur FFMPEG_PATH.'));
        }
        if (error.killed || error.signal === 'SIGTERM') {
          return reject(createUserError('Konversi timeout. Coba video yang lebih pendek.'));
        }
        error.stderr = stderr;
        reject(error);
      }
    );
  });
}

async function downloadVideoToFile(sock, msg, jid, videoMsg, targetPath) {
  const fileLength = Number(videoMsg.fileLength || 0);
  if (fileLength > config.maxVideoBytes) {
    throw createUserError('Video terlalu besar (maks 16MB).');
  }

  const contextInfo = unwrapMessage(msg?.message)?.extendedTextMessage?.contextInfo;
  const downloadTarget = {
    key: {
      remoteJid: jid,
      id: contextInfo?.stanzaId || msg.key?.id,
      participant: contextInfo?.participant
    },
    message: { videoMessage: videoMsg }
  };

  let mediaSource;
  try {
    if (typeof sock.downloadMediaMessage === 'function') {
      mediaSource = await sock.downloadMediaMessage(downloadTarget, 'stream');
    } else {
      try {
        mediaSource = await downloadMediaMessage(
          downloadTarget,
          'stream',
          {},
          { logger, reuploadRequest: sock.updateMediaMessage }
        );
      } catch {
        mediaSource = await downloadContentFromMessage(videoMsg, 'video');
      }
    }
  } catch (err) {
    console.error('[vsticker] Gagal inisialisasi download:', err.message);
    throw createUserError('Gagal mengunduh media. Coba kirim ulang.');
  }

  if (Buffer.isBuffer(mediaSource)) {
    if (mediaSource.length > config.maxVideoBytes) {
      throw createUserError('Video terlalu besar (maks 16MB).');
    }
    await fsp.writeFile(targetPath, mediaSource);
    return;
  }

  const writeStream = fs.createWriteStream(targetPath);
  let downloadedBytes = 0;

  await new Promise((resolve, reject) => {
    let settled = false;
    const fail = (err) => {
      if (settled) return;
      settled = true;
      mediaSource.destroy();
      writeStream.destroy();
      reject(err);
    };

    mediaSource.on('data', (chunk) => {
      downloadedBytes += chunk.length;
      if (downloadedBytes > config.maxVideoBytes) {
        fail(createUserError('Video terlalu besar (maks 16MB).'));
      }
    });

    mediaSource.pipe(writeStream);
    writeStream.on('finish', () => {
      if (!settled) {
        settled = true;
        resolve();
      }
    });
    writeStream.on('error', (err) => {
      console.error('[vsticker] Stream write error:', err.message);
      fail(createUserError('Gagal mengunduh media. Coba kirim ulang.'));
    });
    mediaSource.on('error', (err) => {
      console.error('[vsticker] Media stream error:', err.message);
      fail(createUserError('Gagal mengunduh media. Coba kirim ulang.'));
    });
  });
}

function parseVStickerCommand(body) {
  const formatErr = 'Format salah. Gunakan: /vsticker atau /vsticker [detik]';
  if (typeof body !== 'string') return { valid: false, error: formatErr };

  const trimmed = body.trim().toLowerCase();
  const parts = trimmed.split(/\s+/);
  if (parts[0] !== '/vsticker') return { valid: false, error: formatErr };
  if (parts.length === 1) return { valid: true, duration: 10 };
  if (parts.length > 2 || !/^\/vsticker(?:\s+(\d+(?:\.\d+)?))?$/.test(trimmed)) {
    return { valid: false, error: formatErr };
  }

  const duration = parseFloat(parts[1]);
  if (Number.isNaN(duration)) return { valid: false, error: formatErr };
  if (duration < 1) return { valid: false, error: 'Durasi minimal 1 detik.' };
  if (duration > 10) {
    return {
      valid: true,
      duration: 10,
      warning: 'Durasi maksimal 10 detik. Menggunakan 10 detik pertama.'
    };
  }

  return { valid: true, duration };
}

async function assertValidOutput(outputPath, failureMessage) {
  try {
    const stat = await fsp.stat(outputPath);
    if (stat.size === 0) throw createUserError(failureMessage);
    return stat.size;
  } catch (err) {
    if (err.isUserError) throw err;
    throw createUserError(failureMessage);
  }
}

async function encodeAnimatedWebp(inputPath, outputPath, duration, fps, qv) {
  const scaleFilter = `scale=${config.stickerSize}:${config.stickerSize}:force_original_aspect_ratio=increase,crop=${config.stickerSize}:${config.stickerSize},fps=${fps}`;
  const primaryArgs = [
    '-y', '-i', inputPath,
    '-t', String(duration),
    '-vf', scaleFilter,
    '-c:v', 'libwebp',
    '-lossless', '0',
    '-compression_level', '3',
    '-q:v', String(qv),
    '-loop', '0',
    '-an',
    '-vsync', '0',
    outputPath
  ];

  try {
    await runExecFile(config.ffmpegPath, primaryArgs, 90000);
  } catch (err) {
    if (err.isUserError) throw err;
    const stderr = err.stderr || err.message || '';
    if (!stderr.includes('Unknown encoder') && !stderr.includes('Encoder not found') && !stderr.includes('libwebp')) {
      throw err;
    }

    const fallbackArgs = [
      '-y', '-i', inputPath,
      '-t', String(duration),
      '-vf', scaleFilter,
      '-loop', '0',
      '-an',
      outputPath
    ];
    await runExecFile(config.ffmpegPath, fallbackArgs, 90000);
  }
}

async function convertToVideoSticker(inputPath, outputPath, duration) {
  await encodeAnimatedWebp(inputPath, outputPath, duration, 15, 60);
  let size = await assertValidOutput(outputPath, 'Gagal membuat stiker video. Coba video lain.');

  if (size > config.maxStickerBytes) {
    await encodeAnimatedWebp(inputPath, outputPath, duration, 10, 45);
    size = await assertValidOutput(outputPath, 'Gagal membuat stiker video. Coba video lain.');
    if (size > config.maxStickerBytes) {
      throw createUserError('Video terlalu besar untuk dijadikan stiker. Coba video yang lebih pendek.');
    }
  }
}

async function convertToStaticSticker(inputPath, outputPath) {
  const args = [
    '-y', '-i', inputPath,
    '-vframes', '1',
    '-vf', `scale=${config.stickerSize}:${config.stickerSize}:force_original_aspect_ratio=increase,crop=${config.stickerSize}:${config.stickerSize}`,
    outputPath
  ];

  await runExecFile(config.ffmpegPath, args, 30000);
  await assertValidOutput(outputPath, 'Gagal membuat stiker. Coba video lain.');
}

async function safeUnlink(filePath) {
  try {
    await fsp.unlink(filePath);
  } catch (err) {
    if (err.code !== 'ENOENT') {
      console.error('[vsticker] Gagal menghapus file sementara:', err.message);
    }
  }
}

async function setReactionSafe(sock, jid, key, text) {
  try {
    await sock.sendMessage(jid, { react: { text, key } });
  } catch {
    // non-fatal
  }
}

async function processVideoTask(sock, msg, jid, quotedMsg, options) {
  const { isAnimated, duration = 10, warning = '' } = options;
  let lastSentMsg = null;

  if (!quotedMsg) {
    return sock.sendMessage(jid, { text: 'Balas sebuah video dengan perintah ini.' }, { quoted: msg });
  }

  const videoMsg = extractMediaMessage(quotedMsg, 'video');
  if (!videoMsg) {
    let errorText = 'Media tidak didukung. Kirim video.';
    if (isAnimated && extractMediaMessage(quotedMsg, 'image')) {
      errorText = '/vsticker hanya untuk video. Untuk gambar, gunakan /sticker.';
    } else if (quotedMsg.conversation || quotedMsg.extendedTextMessage) {
      errorText = 'Balas sebuah video atau gambar dengan perintah ini.';
    }
    return sock.sendMessage(jid, { text: errorText }, { quoted: msg });
  }

  if (activeJidLocks.has(jid)) {
    return sock.sendMessage(jid, { text: 'Tunggu, stiker sebelumnya sedang diproses.' }, { quoted: msg });
  }

  activeJidLocks.add(jid);
  const stamp = `${Date.now()}_${Math.random().toString(36).slice(2, 7)}`;
  const prefix = isAnimated ? 'vsticker' : 'vsticker_static';
  const inputPath = path.join(config.tmpDir, `${prefix}_in_${stamp}.mp4`);
  const outputPath = path.join(config.tmpDir, `${prefix}_out_${stamp}.webp`);

  try {
    void setReactionSafe(sock, jid, msg.key, '\u23F3');

    if (warning) {
      lastSentMsg = await sock.sendMessage(jid, { text: warning }, { quoted: msg }).catch(() => lastSentMsg);
    }

    await downloadVideoToFile(sock, msg, jid, videoMsg, inputPath);

    if (isAnimated) {
      await convertToVideoSticker(inputPath, outputPath, duration);
    } else {
      await convertToStaticSticker(inputPath, outputPath);
    }

    const rawWebp = await fsp.readFile(outputPath);
    const stickerBuffer = await addStickerMetadata(rawWebp);
    lastSentMsg = await sock.sendMessage(jid, { sticker: stickerBuffer }, { quoted: msg });

    if (!isAnimated) {
      const infoMsg = await sock.sendMessage(
        jid,
        { text: 'Stiker statis dibuat dari frame pertama video. Gunakan /vsticker untuk stiker bergerak.' },
        { quoted: msg }
      ).catch(() => null);
      if (infoMsg) lastSentMsg = infoMsg;
    }

    return lastSentMsg;
  } catch (err) {
    console.error('[vsticker] Error:', err.message);
    const replyText = err.isUserError
      ? err.message
      : (isAnimated ? 'Gagal membuat stiker video. Coba video lain.' : 'Gagal membuat stiker. Coba video lain.');

    return sock.sendMessage(jid, { text: replyText }, { quoted: msg }).catch(() => lastSentMsg);
  } finally {
    activeJidLocks.delete(jid);
    void setReactionSafe(sock, jid, msg.key, '');
    await Promise.all([safeUnlink(inputPath), safeUnlink(outputPath)]);
  }
}

function handleVSticker(sock, msg, jid, quotedMsg, duration = 10, warning = '') {
  return processVideoTask(sock, msg, jid, quotedMsg, { isAnimated: true, duration, warning });
}

function handleStaticStickerFromVideo(sock, msg, jid, quotedMsg) {
  return processVideoTask(sock, msg, jid, quotedMsg, { isAnimated: false });
}

module.exports = {
  parseVStickerCommand,
  convertToVideoSticker,
  convertToStaticSticker,
  handleVSticker,
  handleStaticStickerFromVideo
};
