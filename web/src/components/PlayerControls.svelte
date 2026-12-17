<script>
  import { seekBy, toggleFullscreen } from '../lib/player.js'

  // PlayerControls is the control bar both players share, drawn along the bottom of their
  // .ff-player-frame in place of the browser's own bar. It also owns when the player's chrome
  // shows: while the pointer moves over the frame, while paused, while the subtitle menu is
  // open or the seek bar is dragged; otherwise it fades out (with the cursor) once the mouse
  // rests. `extra` holds the player's own buttons (episode or video jumps); `seekKeys` says
  // whether the arrow keys seek, so the 10-second buttons name them only when they do.
  let { video, extra, seekKeys = true } = $props()

  // How long the mouse must rest before the chrome fades out.
  const idleAfter = 3000

  let bar = $state(null)
  let seekEl = $state(null)

  let paused = $state(true)
  let time = $state(0)
  let duration = $state(0)
  let bufferedTo = $state(0)
  let volume = $state(1)
  let muted = $state(false)
  let waiting = $state(false)
  let tracks = $state([])
  let fullscreen = $state(false)

  let idle = $state(true)
  let menuOpen = $state(false)
  let scrubbing = $state(false)
  let scrubTime = $state(0)
  let hover = $state(null)

  const shown = $derived(!idle || paused || menuOpen || scrubbing)
  const shownTime = $derived(scrubbing ? scrubTime : time)
  const played = $derived(duration > 0 ? Math.min(100, (shownTime / duration) * 100) : 0)
  const loaded = $derived(duration > 0 ? Math.min(100, (bufferedTo / duration) * 100) : 0)
  const subtitleOn = $derived(tracks.some((t) => t.showing))

  function clock(s) {
    if (!Number.isFinite(s) || s < 0) s = 0
    s = Math.floor(s)
    const h = Math.floor(s / 3600)
    const m = Math.floor((s % 3600) / 60)
    const sec = String(s % 60).padStart(2, '0')
    return h > 0 ? h + ':' + String(m).padStart(2, '0') + ':' + sec : m + ':' + sec
  }

  function bufferedEnd(v) {
    const b = v.buffered
    for (let i = 0; i < b.length; i++) {
      if (b.start(i) <= v.currentTime + 0.5 && v.currentTime <= b.end(i)) return b.end(i)
    }
    return 0
  }

  // Mirror the video's state. Bound per element, so a new source on the same element (next
  // episode, an HLS rebuild) keeps the bar in step.
  $effect(() => {
    const v = video
    if (!v) return
    const sync = () => {
      paused = v.paused
      time = v.currentTime
      duration = Number.isFinite(v.duration) ? v.duration : 0
      bufferedTo = bufferedEnd(v)
      volume = v.volume
      muted = v.muted
    }
    const syncTracks = () => {
      tracks = Array.from(v.textTracks)
        .filter((t) => t.kind === 'subtitles' || t.kind === 'captions')
        .map((t) => ({ track: t, label: t.label || t.language || 'Subtitles', showing: t.mode === 'showing' }))
    }
    const onWaiting = () => (waiting = true)
    const onFlowing = () => (waiting = false)
    const media = ['play', 'pause', 'timeupdate', 'durationchange', 'progress', 'volumechange', 'loadedmetadata', 'emptied', 'seeked']
    const flowing = ['playing', 'canplay', 'pause', 'emptied', 'error']
    media.forEach((n) => v.addEventListener(n, sync))
    flowing.forEach((n) => v.addEventListener(n, onFlowing))
    v.addEventListener('waiting', onWaiting)
    const tl = v.textTracks
    tl.addEventListener('addtrack', syncTracks)
    tl.addEventListener('removetrack', syncTracks)
    tl.addEventListener('change', syncTracks)
    sync()
    syncTracks()
    return () => {
      media.forEach((n) => v.removeEventListener(n, sync))
      flowing.forEach((n) => v.removeEventListener(n, onFlowing))
      v.removeEventListener('waiting', onWaiting)
      tl.removeEventListener('addtrack', syncTracks)
      tl.removeEventListener('removetrack', syncTracks)
      tl.removeEventListener('change', syncTracks)
    }
  })

  // Activity on the frame wakes the chrome until the mouse rests again; leaving the frame
  // hides it at once. A tap on hidden chrome only reveals it, so a touch user is not pausing
  // the video just to reach the bar; a click with a mouse (or a tap on visible chrome) on the
  // video toggles play/pause and a double-click toggles fullscreen.
  $effect(() => {
    const v = video
    const frame = bar?.closest('.ff-player-frame')
    if (!v || !frame) return
    let timer = null
    let revealOnly = false
    const wake = () => {
      clearTimeout(timer)
      idle = false
      timer = setTimeout(() => (idle = true), idleAfter)
    }
    // Browsers fire mousemove at a still cursor whenever the layout under it changes - entering
    // fullscreen, or the bar's own clock and seek bar ticking - so only a move to a new spot on
    // the screen counts.
    let lastX = null
    let lastY = null
    const onMove = (e) => {
      if (e.screenX === lastX && e.screenY === lastY) return
      lastX = e.screenX
      lastY = e.screenY
      wake()
    }
    const onDown = (e) => {
      revealOnly = e.pointerType === 'touch' && !shown
      wake()
    }
    // A fullscreen player can be left too, for another monitor.
    const onLeave = () => {
      clearTimeout(timer)
      idle = true
    }
    const onVideoClick = () => {
      if (revealOnly) return
      if (v.paused) v.play?.().catch(() => {})
      else v.pause()
    }
    const onVideoDouble = () => toggleFullscreen(v)
    const onFullscreen = () => {
      fullscreen = !!document.fullscreenElement
      wake()
    }
    frame.addEventListener('mousemove', onMove)
    frame.addEventListener('pointerdown', onDown, true)
    frame.addEventListener('mouseleave', onLeave)
    frame.addEventListener('focusin', wake)
    v.addEventListener('click', onVideoClick)
    v.addEventListener('dblclick', onVideoDouble)
    // Keyboard seeks and volume steps show the bar briefly, like a native one would.
    v.addEventListener('seeking', wake)
    v.addEventListener('volumechange', wake)
    document.addEventListener('fullscreenchange', onFullscreen)
    fullscreen = !!document.fullscreenElement
    return () => {
      clearTimeout(timer)
      frame.removeEventListener('mousemove', onMove)
      frame.removeEventListener('pointerdown', onDown, true)
      frame.removeEventListener('mouseleave', onLeave)
      frame.removeEventListener('focusin', wake)
      v.removeEventListener('click', onVideoClick)
      v.removeEventListener('dblclick', onVideoDouble)
      v.removeEventListener('seeking', wake)
      v.removeEventListener('volumechange', wake)
      document.removeEventListener('fullscreenchange', onFullscreen)
    }
  })

  $effect(() => {
    const frame = bar?.closest('.ff-player-frame')
    frame?.classList.toggle('ff-chrome-off', !shown)
  })

  // Subtitles render at the bottom of the video, under the bar. While the bar shows, every
  // cue of a showing track is lifted by about the bar's height in cue lines, and dropped back
  // when it hides. Cues load after a track turns on, so each cuechange lifts the new ones too.
  $effect(() => {
    const v = video
    if (!v || !bar) return
    const showing = tracks.filter((t) => t.showing).map((t) => t.track)
    fullscreen // re-measure when the video grows into or shrinks out of fullscreen
    const lineHeight = Math.max(1, v.clientHeight * 0.05)
    const line = shown ? -(Math.ceil(bar.offsetHeight / lineHeight) + 1) : 'auto'
    const place = (cues) => {
      for (const cue of cues ?? []) if (cue.line !== line) cue.line = line
    }
    const onCue = (e) => place(e.target.activeCues)
    for (const t of showing) {
      place(t.cues)
      t.addEventListener('cuechange', onCue)
    }
    return () => showing.forEach((t) => t.removeEventListener('cuechange', onCue))
  })

  $effect(() => {
    if (!menuOpen) return
    const close = (e) => {
      if (e.type === 'keydown' && e.key !== 'Escape') return
      if (e.type === 'pointerdown' && e.target.closest?.('.ff-sub-menu, .ff-sub-toggle')) return
      menuOpen = false
    }
    window.addEventListener('pointerdown', close)
    window.addEventListener('keydown', close)
    return () => {
      window.removeEventListener('pointerdown', close)
      window.removeEventListener('keydown', close)
    }
  })

  function togglePlay() {
    if (!video) return
    if (video.paused) video.play?.().catch(() => {})
    else video.pause()
  }

  function timeAt(e) {
    const r = seekEl.getBoundingClientRect()
    const f = r.width > 0 ? Math.min(1, Math.max(0, (e.clientX - r.left) / r.width)) : 0
    return { x: f * r.width, t: f * duration }
  }

  // Dragging only moves the bar; the seek happens on release, so an HLS stream is not asked
  // for a segment at every pointer move.
  function scrubStart(e) {
    if (!duration || e.button > 0) return
    seekEl.setPointerCapture(e.pointerId)
    scrubbing = true
    scrubTime = timeAt(e).t
  }
  function scrubMove(e) {
    const at = timeAt(e)
    hover = at
    if (scrubbing) scrubTime = at.t
  }
  function scrubEnd(e) {
    if (!scrubbing) return
    scrubbing = false
    if (e.type !== 'pointercancel' && video) video.currentTime = scrubTime
  }

  function setVolume(e) {
    if (!video) return
    video.volume = Number(e.target.value)
    video.muted = video.volume === 0
  }

  function toggleMute() {
    if (!video) return
    if (video.muted || video.volume === 0) {
      video.muted = false
      if (video.volume === 0) video.volume = 0.5
    } else {
      video.muted = true
    }
  }

  function pickSubtitle(chosen) {
    for (const t of tracks) if (t.track !== chosen) t.track.mode = 'disabled'
    if (chosen) chosen.mode = 'showing'
    menuOpen = false
  }
</script>

{#if waiting && !paused}
  <div class="ff-player-spinner" aria-label="Loading"></div>
{/if}

<!-- A mouse press never moves focus into the bar (the volume slider aside, which needs it to
     drag): a focused button would otherwise turn focus-visible on the next key press. -->
<div class="ff-controls ff-player-overlay" role="presentation" bind:this={bar} onmousedown={(e) => e.target.type !== 'range' && e.preventDefault()}>
  <div
    class="ff-seek"
    class:ff-seek-active={scrubbing}
    role="slider"
    tabindex="-1"
    aria-label="Seek"
    aria-valuemin="0"
    aria-valuemax={Math.floor(duration)}
    aria-valuenow={Math.floor(shownTime)}
    aria-valuetext={clock(shownTime)}
    bind:this={seekEl}
    onpointerdown={scrubStart}
    onpointermove={scrubMove}
    onpointerup={scrubEnd}
    onpointercancel={scrubEnd}
    onpointerleave={() => (hover = null)}
  >
    <div class="ff-seek-track">
      <div class="ff-seek-loaded" style:width="{loaded}%"></div>
      <div class="ff-seek-played" style:width="{played}%"></div>
      <div class="ff-seek-handle" style:left="{played}%"></div>
    </div>
    {#if hover && duration > 0}
      <div class="ff-seek-tip" style:left="{hover.x}px">{clock(scrubbing ? scrubTime : hover.t)}</div>
    {/if}
  </div>

  <div class="ff-controls-row">
    <div class="ff-controls-group">
      <button class="ff-ctl-btn ff-ctl-play" title={paused ? 'Play (space)' : 'Pause (space)'} onclick={togglePlay}>
        {paused ? '\u25B6' : '\u275A\u275A'}
      </button>
      <button class="ff-ctl-btn" title={seekKeys ? 'Back 10 seconds (←)' : 'Back 10 seconds'} onclick={() => seekBy(video, -10)}>&#8634; 10</button>
      <button class="ff-ctl-btn" title={seekKeys ? 'Forward 10 seconds (→)' : 'Forward 10 seconds'} onclick={() => seekBy(video, 10)}>10 &#8635;</button>
      {@render extra?.()}
      <span class="ff-ctl-time">{clock(shownTime)} / {clock(duration)}</span>
      <div class="ff-ctl-volume">
        <button class="ff-ctl-btn" title={muted ? 'Unmute' : 'Mute'} onclick={toggleMute}>
          {muted || volume === 0 ? '\u{1F507}' : '\u{1F50A}'}
        </button>
        <input
          class="ff-ctl-range"
          type="range"
          min="0"
          max="1"
          step="0.05"
          aria-label="Volume (↑/↓)"
          title="Volume (↑/↓)"
          value={muted ? 0 : volume}
          oninput={setVolume}
          onchange={(e) => e.currentTarget.blur()}
        />
      </div>
    </div>
    <div class="ff-controls-group">
      {#if tracks.length}
        <div class="ff-sub">
          <button
            class="ff-ctl-btn ff-sub-toggle"
            class:ff-ctl-on={subtitleOn}
            title="Subtitles"
            aria-expanded={menuOpen}
            onclick={() => (menuOpen = !menuOpen)}>CC</button
          >
          {#if menuOpen}
            <div class="ff-sub-menu" role="menu">
              <button class="ff-sub-item" class:ff-sub-current={!subtitleOn} role="menuitemradio" aria-checked={!subtitleOn} onclick={() => pickSubtitle(null)}>Off</button>
              {#each tracks as t}
                <button class="ff-sub-item" class:ff-sub-current={t.showing} role="menuitemradio" aria-checked={t.showing} onclick={() => pickSubtitle(t.track)}>{t.label}</button>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
      <button class="ff-ctl-btn" title={fullscreen ? 'Exit fullscreen (f)' : 'Fullscreen (f)'} onclick={() => toggleFullscreen(video)}>&#x26F6;</button>
    </div>
  </div>
</div>
