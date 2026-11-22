(() => {
 const panel = document.querySelector('#viewer');
 const status = panel.querySelector('[role=status]');
 const stop = panel.querySelector('#viewer-stop');
 const link = panel.querySelector('a');
 let active;

 function finish(message) {
  const session = active;
  active = undefined;
  if (session) {
   clearTimeout(session.timer);
   session.events.abort();
   session.player?.destroy();
   session.media.removeAttribute('src');
   session.media.load();
  }
  stop.disabled = true;
  status.textContent = message;
 }

 function play(button) {
  finish('');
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
  const session = {media, events};
  active = session;
  stop.disabled = false;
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
    const source = {type: 'mpegts', isLive: true, url: link.href};
    if (radio) source.hasVideo = false;
    const player = session.player = ts.createPlayer(source, {
     lazyLoad: false, autoCleanupSourceBuffer: true,
    });
    player.on(ts.Events.ERROR, (type, detail, info) => {
     const code = info?.code;
     fail(code === 503 ? 'The tuner or signal is unavailable.' : 'Playback failed (' + detail + ').');
    });
    player.attachMediaElement(media);
    player.load();
   } else {
    media.src = link.href;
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

 document.querySelector('#chans').addEventListener('click', event => {
  const button = event.target.closest('button[data-play]');
  if (button) play(button);
 });
 stop.addEventListener('click', () => finish('Stopped.'));
 panel.querySelector('#viewer-copy').addEventListener('click', async () => {
  try {
   await navigator.clipboard.writeText(link.href);
  } catch {
   window.prompt('Copy this stream URL', link.href);
  }
 });
 window.addEventListener('pagehide', () => finish('Stopped.'));
})();
