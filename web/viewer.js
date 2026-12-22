(() => {
 const panel = document.querySelector('#viewer');
 const status = panel.querySelector('[role=status]');
 const stop = panel.querySelector('#viewer-stop');
 const retry = panel.querySelector('#viewer-play');
 const link = panel.querySelector('a');
 const audioInfo = panel.querySelector('#viewer-audio');
 let active;
 let selected;

 function finish(message) {
  const session = active;
  active = undefined;
  if (session) {
   clearTimeout(session.timer);
   session.events.abort();
   // Each cleanup step must run even if the player is already in an error state.
   const cleanup = [
    () => session.media.pause(),
    () => session.player?.unload(),
    () => session.player?.detachMediaElement(),
    () => session.player?.destroy(),
    () => { session.media.removeAttribute('src'); session.media.load(); },
   ];
   for (const release of cleanup) {
    try { release(); } catch { /* Continue releasing the remaining resources. */ }
   }
   session.button.textContent = 'Play';
   session.button.setAttribute('aria-pressed', 'false');
  }
  stop.disabled = true;
  stop.title = 'Nothing is playing';
  retry.disabled = !selected;
  retry.title = selected ? '' : 'Choose a channel first';
  status.textContent = message;
 }

 function play(button, transcode) {
  selected = button;
  finish('');
  audioInfo.textContent = '';
  panel.hidden = false;
  panel.querySelector('h3').textContent = button.dataset.name;
  link.href = button.dataset.play;
  const radio = button.dataset.radio === 'true';
  const media = panel.querySelector(radio ? 'audio' : 'video');
  panel.querySelector('audio').hidden = !radio;
  panel.querySelector('video').hidden = radio;
  const ts = window.mpegts;
  const useMSE = ts?.getFeatureList().mseLivePlayback;
  if (!useMSE && !media.canPlayType('video/mp2t')) {
   finish('Browser playback is unavailable. Open the raw stream in VLC.');
   return;
  }

  const events = new AbortController();
  const session = {media, events, button};
  // Raw TS for the VLC link; ?transcode=1 re-encodes to H.264/AAC for the browser.
  const src = transcode ? link.href + '?transcode=1' : link.href;
  active = session;
  retry.disabled = true;
  retry.title = 'Already playing';
  button.textContent = 'Stop';
  button.setAttribute('aria-pressed', 'true');
  stop.disabled = false;
  stop.title = '';
  status.textContent = 'Connecting…';
  const fail = message => {
   if (active === session) finish(message + ' You can open the raw stream in VLC.');
  };
  session.timer = setTimeout(() => fail('Playback did not start within 15 seconds.'), 15000);
  const listen = (event, fn) => media.addEventListener(event, fn, {signal: events.signal});
  listen('playing', () => {
   clearTimeout(session.timer);
   status.textContent = 'Playing';
  });
  listen('waiting', () => { status.textContent = 'Buffering…'; });
  listen('pause', () => { status.textContent = 'Paused'; });
  listen('ended', () => finish('Stream ended.'));
  listen('error', () => fail('The browser could not play this stream.'));
  try {
   if (useMSE) {
    const source = {type: 'mpegts', isLive: true, url: src};
    if (radio) source.hasVideo = false;
    const player = session.player = ts.createPlayer(source, {
     lazyLoad: false, autoCleanupSourceBuffer: true,
    });
    player.on(ts.Events.MEDIA_INFO, info => {
     if (active !== session) return;
     const codec = info.audioCodec;
     const mse = window.MediaSource || window.ManagedMediaSource;
     if (info.hasAudio === false) {
      audioInfo.textContent = 'No audio track was recognized. Try the raw stream in VLC.';
     } else if (codec) {
      const supported = mse?.isTypeSupported('audio/mp4; codecs="' + codec + '"');
      audioInfo.textContent = supported === false
       ? 'This browser cannot decode the audio (' + codec + '). Open the stream in VLC for sound.'
       : 'Audio: ' + codec;
     }
    });
    player.on(ts.Events.ERROR, (type, detail, info) => {
     if (active !== session) return;
     // The browser cannot decode this codec (MPEG-2/HEVC/AC-3); retry once asking
     // the server to transcode to H.264/AAC. If that also fails (e.g. no ffmpeg), give up.
     if (!transcode && detail === ts.ErrorDetails.MEDIA_MSE_ERROR) {
      status.textContent = 'Switching to server transcoding…';
      play(session.button, true);
      return;
     }
     const code = info?.code;
     fail(code === 503 ? 'The tuner or signal is unavailable.' : 'Playback failed (' + detail + ').');
    });
    player.attachMediaElement(media);
    player.load();
   } else {
    media.src = src;
   }
   media.play().catch(error => {
    if (active !== session) return;
    if (error.name === 'NotAllowedError') {
     status.textContent = 'Use the media controls to start playback.';
    } else {
     fail('The browser could not start playback.');
    }
   });
  } catch {
   fail('The browser could not start playback.');
  }
 }

 const table = document.querySelector('#chans');
 // Scans and logo changes rebuild the table; follow the channel to its new button.
 table.addEventListener('refresh', () => {
  const button = selected && [...table.querySelectorAll('button[data-play]')].find(b => b.dataset.play === selected.dataset.play);
  if (!button) return;
  selected = button;
  if (active) {
   active.button = button;
   button.textContent = 'Stop';
   button.setAttribute('aria-pressed', 'true');
  }
 });
 table.addEventListener('click', event => {
  const button = event.target.closest('button[data-play]');
  if (button) {
   if (active?.button === button) finish('Stopped. Press Play to retry.');
   else play(button);
  }
  const copy = event.target.closest('button[data-copy]');
  if (copy) copyStream(copy, new URL(copy.dataset.copy, window.location.href).href);
 });
 stop.addEventListener('click', () => finish('Stopped.'));
 retry.addEventListener('click', () => {
  if (selected && !active) play(selected);
 });
 async function copyStream(button, url) {
  let copied = false;
  // execCommand supports copying on ordinary LAN HTTP, where Clipboard API
  // access is unavailable. Invoke it synchronously within the user's click.
  function fallback() {
   const field = document.createElement('textarea');
   field.value = url;
   field.style.cssText = 'position:fixed;left:-9999px;top:0';
   field.setAttribute('readonly', '');
   document.body.appendChild(field);
   field.select();
   try { return document.execCommand('copy'); }
   finally { field.remove(); button.focus(); }
  }
  try {
   if (navigator.clipboard?.writeText) {
    try { await navigator.clipboard.writeText(url); copied = true; }
    catch { copied = fallback(); }
   } else copied = fallback();
  } catch { copied = false; }
  button.textContent = copied ? 'Copied!' : 'Copy failed';
  if (!copied) status.textContent = 'Clipboard access failed. Use the raw stream link to copy the URL.';
  clearTimeout(button.copyTimer);
  button.copyTimer = setTimeout(() => { button.textContent = 'Copy stream URL'; }, 2000);
 }
 panel.querySelector('#viewer-copy').addEventListener('click', event => {
  copyStream(event.currentTarget, link.href);
 });
 window.addEventListener('pagehide', () => finish('Stopped.'));
})();
