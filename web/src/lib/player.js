// Shared behaviour for the two <video> players (media detail and TokTok): seeking and
// fullscreen. Their control bar and its show/hide logic live in PlayerControls.svelte.

export function seekBy(el, seconds) {
  if (!el || !Number.isFinite(el.duration)) return
  el.currentTime = Math.min(el.duration, Math.max(0, el.currentTime + seconds))
}

// toggleFullscreen fullscreens the player's frame rather than the bare <video>, so the
// control bar comes along; a video without a frame goes fullscreen on its own. iPhone
// Safari cannot fullscreen an element, only a video through its own player.
export function toggleFullscreen(el) {
  if (document.fullscreenElement) {
    document.exitFullscreen?.().catch(() => {})
    return
  }
  const target = el?.closest('.ff-player-frame') ?? el
  if (target?.requestFullscreen) target.requestFullscreen().catch(() => {})
  else el?.webkitEnterFullscreen?.()
}
