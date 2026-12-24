// Key events for a Linux guest whose X server takes them straight from the
// viewer. Such a server follows each event literally: it repeats nothing by
// itself, presses again a key that is already down, and adds or drops Shift
// to produce exactly the symbol it was given. A physical keyboard on the
// guest behaves otherwise, and so did the screen-scraping server used before,
// so the three differences are settled here, before the events are sent.

import { isWindows } from "./platform.mjs";

// X11 defaults of the guest display.
const REPEAT_DELAY = 660;
const REPEAT_INTERVAL = 40;

const SHIFT = new Set([0xffe1, 0xffe2]);
const CONTROL = new Set([0xffe3, 0xffe4]);
// Meta, Alt, Super and Hyper can combine with Control, including Windows AltGr.
const OTHER_MODIFIERS = new Set([0xffe7, 0xffe8, 0xffe9, 0xffea, 0xffeb, 0xffec, 0xffed, 0xffee]);
const LEVEL_SWITCH = new Set([0xff7e, 0xfe03, 0xfe11]);
// Keys that never repeat: every modifier and lock.
const quiet = keysym => (keysym >= 0xffe1 && keysym <= 0xffee) ||
  LEVEL_SWITCH.has(keysym) || [0xff7f, 0xff14, 0xfe08].includes(keysym);

// The two symbols of each key that carries no letter, on the guest's US layout.
const LEVELS = {
  Backquote: "`~", Digit1: "1!", Digit2: "2@", Digit3: "3#", Digit4: "4$", Digit5: "5%", Digit6: "6^",
  Digit7: "7&", Digit8: "8*", Digit9: "9(", Digit0: "0)", Minus: "-_", Equal: "=+", BracketLeft: "[{",
  BracketRight: "]}", Backslash: "\\|", Semicolon: ";:", Quote: "'\"", Comma: ",<", Period: ".>", Slash: "/?",
};

// In a shortcut the held Shift decides which symbol of the key is meant. Hosts
// disagree here: macOS reports a lowercase letter for Command+Shift+Z, and a
// host with Caps Lock on reports an uppercase one for Control+C.
function shortcutKeysym(keysym, code, shift) {
  if (keysym >= 0x61 && keysym <= 0x7a) return shift ? keysym - 0x20 : keysym;
  if (keysym >= 0x41 && keysym <= 0x5a) return shift ? keysym : keysym + 0x20;
  const levels = LEVELS[code];
  if (shift && levels && keysym === levels.charCodeAt(0)) return levels.charCodeAt(1);
  return keysym;
}

export function guestKeys(send, { timers = globalThis, hostRepeat = isWindows } = {}) {
  // Sent keysym of every key that is down, by physical key where one is known.
  const down = new Map();
  let repeating = null, timer = null;
  const identity = (keysym, code) => code || `keysym:${keysym}`;
  const held = set => {
    for (const sym of down.values()) if (set.has(sym)) return true;
    return false;
  };
  const quietNow = () => {
    if (timer !== null) timers.clearTimeout(timer);
    timer = repeating = null;
  };
  const repeat = (id, keysym, code, delay) => {
    repeating = id;
    timer = timers.setTimeout(() => {
      if (repeating !== id || !down.has(id)) return;
      send(keysym, code, true);
      repeat(id, keysym, code, REPEAT_INTERVAL);
    }, delay);
  };
  const sendKey = (keysym, code, isDown) => {
    if (isDown === undefined) {
      // Confirmed ASCII arrives without a physical code. AltGr may still
      // hold Control on the wire. Keep the character literal, then restore
      // the held modifiers for the next shortcut and its real releases.
      if (!code && keysym >= 0x20 && keysym <= 0x7e && down.size) {
        const modifiers = [...down].filter(([, sym]) =>
          CONTROL.has(sym) || OTHER_MODIFIERS.has(sym) || LEVEL_SWITCH.has(sym) || SHIFT.has(sym));
        if (modifiers.length) {
          quietNow();
          for (let i = modifiers.length - 1; i >= 0; i--) send(modifiers[i][1], modifiers[i][0], false);
          send(keysym, code, true);
          send(keysym, code, false);
          for (const [key, sym] of modifiers) send(sym, key, true);
          return;
        }
      }
      sendKey(keysym, code, true);
      sendKey(keysym, code, false);
      return;
    }
    const id = identity(keysym, code);
    if (!isDown) {
      if (repeating === id) quietNow();
      // Release what was pressed, whatever Shift has done since.
      const pressed = down.get(id);
      down.delete(id);
      send(pressed ?? keysym, code, false);
      return;
    }
    // Windows delivers repeated keydowns in both WebView2 and the native
    // editor. A delayed or missing keyup must never start a second stream.
    if (down.has(id)) {
      const pressed = down.get(id);
      if (hostRepeat && pressed && !quiet(pressed)) send(pressed, code, true);
      return;
    }
    const control = held(CONTROL), other = held(OTHER_MODIFIERS);
    // On a non-Latin layout Ctrl+A can arrive as Ctrl+ф. Preserve literal
    // ASCII (including QWERTZ) and X11 function, dead and composition keys.
    if (control && !other && !held(LEVEL_SWITCH) && /^Key[A-Z]$/.test(code) &&
        ((keysym >= 0xa0 && keysym < 0xfe00) || (keysym >= 0x01000100 && keysym <= 0x0110ffff))) {
      keysym = code.charCodeAt(3);
    }
    const sent = keysym && (control || other) ? shortcutKeysym(keysym, code, held(SHIFT)) : keysym;
    down.set(id, sent);
    send(sent, code, true);
    if (hostRepeat || !keysym || quiet(keysym)) return;
    // As on a keyboard, only the key pressed last repeats.
    quietNow();
    repeat(id, sent, code, REPEAT_DELAY);
  };
  return {
    sendKey,
    stop() {
      quietNow();
      down.clear();
    },
  };
}
