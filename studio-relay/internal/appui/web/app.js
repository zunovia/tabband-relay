// The relay's local page. It reads /api/state every few seconds and draws it.
// Everything is written with textContent (never as HTML).
"use strict";
(function () {
  var key = new URLSearchParams(location.search).get("k") || "";
  // The first tag in navigator.languages that we have words for; else English.
  function pickLang(list) {
    for (var i = 0; i < list.length; i++) {
      var tag = String(list[i] || "").toLowerCase();
      // Any tag with a Hant subtag (zh-Hant-TW, zh-cmn-Hant ...) is Traditional Chinese.
      var skip = tag.split("-").indexOf("hant") >= 0;
      for (var j = 0; j < LANG_SKIP.length; j++) {
        if (tag === LANG_SKIP[j] || tag.indexOf(LANG_SKIP[j] + "-") === 0) skip = true;
      }
      if (skip) continue;
      var base = tag.split("-")[0];
      if (Object.prototype.hasOwnProperty.call(LANG_TABLE, base)) return LANG_TABLE[base];
    }
    return "en";
  }
  var lang = pickLang(navigator.languages && navigator.languages.length ? navigator.languages : [navigator.language || "en"]);
  var T = STRINGS[lang];
  document.documentElement.lang = lang;
  document.title = T.title;

  function $(id) { return document.getElementById(id); }
  function fill(s, vars) {
    return s.replace(/\{(\w+)\}/g, function (_, k) { return String(vars[k]); });
  }
  function url(path) { return path + "?k=" + encodeURIComponent(key); }

  $("title").textContent = T.title;
  $("pair-head").textContent = T.pair_head;
  $("pair-help").textContent = T.pair_help;
  $("step1").textContent = T.step1;
  $("step2").textContent = T.step2;
  $("uri-label").textContent = T.uri_label;
  $("copy").textContent = T.copy;
  $("renew").textContent = T.renew;
  $("ace-head").textContent = T.ace_head;
  $("phones-head").textContent = T.phones_head;
  $("stop").textContent = T.stop;
  $("phones-none").textContent = T.phones_none;

  var timer = null;
  var stopped = false;
  var expiresAt = 0;      // performance.now() based, so a changed clock does not matter
  var serial = null;
  var current = null;
  var confirmingId = null; // the phone whose "disconnect" is waiting for a yes
  var busyId = null;       // the phone being disconnected now
  var phonesSig = "";
  var focusWant = null;    // { id, act } to focus after the list is drawn again
  var expiredShown = false;

  function aceView(ace) {
    var k;
    if (!ace.reachable) k = "unreachable";
    else if (["ready", "warming", "failed", "cold"].indexOf(ace.readiness) >= 0) k = ace.readiness;
    else k = "connected";
    var dot = { ready: "ok", connected: "ok", warming: "warn", unreachable: "bad", failed: "bad", cold: "warn" }[k];
    return { state: T["ace_" + k], hint: T["ace_" + k + "_hint"], dot: dot };
  }

  function tick() {
    var p = current && current.pairing;
    if (!p) return;
    if (p.open) {
      var left = Math.max(0, Math.round((expiresAt - performance.now()) / 1000));
      // The countdown is not a live region (a screen reader would read it every second);
      // only the change to "expired" goes to the status line, once.
      $("remaining").textContent = left > 0 ? fill(T.remaining, { m: Math.floor(left / 60), s: left % 60 }) : "";
      setExpired(left <= 0);
    }
  }

  function setExpired(on) {
    if (on === expiredShown) return;
    expiredShown = on;
    $("expired").textContent = on ? T.expired : "";
  }

  function button(label, cls, onclick) {
    var b = document.createElement("button");
    b.type = "button";
    b.className = cls;
    b.textContent = label;
    b.addEventListener("click", onclick);
    return b;
  }

  // Characters that draw nothing (spaces, format and control characters, the Hangul
  // fillers U+115F/1160/3164/FFA0, the Braille blank U+2800, ...). A name made only of
  // these looks empty, so the page shows "unnamed" and the id instead.
  var INVISIBLE = /[\p{Z}\p{C}͏ᅟᅠ឴឵᠋-᠎⠀ㅤﾠ]/gu;
  function hasVisible(s) { return String(s || "").replace(INVISIBLE, "") !== ""; }
  function labelOf(d) { return hasVisible(d.name) ? d.name : fill(T.phone_unnamed, { id: d.id }); }

  // The "disconnect this phone?" sentence. The name goes into a <bdi> (its own
  // direction), so a right-to-left name cannot reorder the quotes and the question mark.
  function confirmText(p, name) {
    var parts = T.revoke_confirm.split("{name}");
    p.appendChild(document.createTextNode(parts[0]));
    var who = document.createElement("bdi");
    who.textContent = name;
    p.appendChild(who);
    p.appendChild(document.createTextNode(parts[1]));
  }

  // The line under the list ("Disconnected" goes away by itself; a failure stays until the next action).
  var REVOKED_MSG_MS = 6000;
  var msgTimer = null;
  function phonesMsg(text, ttl) {
    clearTimeout(msgTimer);
    msgTimer = null;
    $("phones-msg").textContent = text;
    if (text && ttl) msgTimer = setTimeout(function () { $("phones-msg").textContent = ""; msgTimer = null; }, ttl);
  }

  function renderPhones(list) {
    var unreadable = !!(current && current.devices_error);
    var seen = false;
    for (var i = 0; i < list.length; i++) if (list[i].id === confirmingId) seen = true;
    if (!seen) confirmingId = null;
    var sig = JSON.stringify([list, confirmingId, busyId, unreadable]);
    if (sig === phonesSig) return;
    phonesSig = sig;
    var ul = $("phones-list");
    while (ul.firstChild) ul.removeChild(ul.firstChild);
    // "none yet" is only true when the record could be read
    var none = $("phones-none");
    none.textContent = unreadable ? T.phones_error : T.phones_none;
    none.className = unreadable ? "small phones-error" : "small";
    none.hidden = list.length > 0;
    var toFocus = null;
    var focusHead = !!(focusWant && focusWant.act === "head");
    list.forEach(function (d) {
      var label = labelOf(d);
      var li = document.createElement("li");
      var name = document.createElement("p");
      name.className = "phone-name";
      name.dir = "auto";
      name.textContent = label;
      li.appendChild(name);
      [fill(T.phone_created, { d: d.created || "-" }), fill(T.phone_seen, { d: d.last_seen || "-" })].forEach(function (line) {
        var p = document.createElement("p");
        p.className = "phone-dates small";
        p.textContent = line;
        li.appendChild(p);
      });
      var actions = document.createElement("div");
      actions.className = "phone-actions";
      if (confirmingId === d.id) {
        var q = document.createElement("p");
        q.className = "phone-confirm";
        q.id = "confirm-" + d.id;
        confirmText(q, label);
        li.appendChild(q);
        var yes = button(T.revoke_do, "btn-sm revoke", function () { revoke(d.id); });
        var no = button(T.cancel, "btn-sm", function () { phonesMsg(""); confirmingId = null; focusWant = { id: d.id, act: "revoke" }; renderPhones(current.devices || []); });
        yes.setAttribute("aria-describedby", q.id);
        no.setAttribute("aria-describedby", q.id);
        yes.disabled = no.disabled = busyId === d.id;
        actions.appendChild(yes);
        actions.appendChild(no);
        if (focusWant && focusWant.id === d.id && focusWant.act === "cancel") toFocus = no;
      } else {
        var rv = button(T.revoke, "btn-sm revoke", function () { phonesMsg(""); confirmingId = d.id; focusWant = { id: d.id, act: "cancel" }; renderPhones(current.devices || []); });
        // every button says which phone it is for (the name is an attribute value, never HTML)
        rv.setAttribute("aria-label", fill(T.revoke_for, { name: label }));
        actions.appendChild(rv);
        if (focusWant && focusWant.id === d.id && focusWant.act === "revoke") toFocus = rv;
      }
      li.appendChild(actions);
      ul.appendChild(li);
    });
    if (focusHead) $("phones-head").focus();
    else if (toFocus) toFocus.focus();
    focusWant = null;
  }

  function revoke(id) {
    busyId = id;
    phonesMsg("");
    // The buttons are redrawn (disabled) while the request runs and the phone is gone
    // afterwards, so keyboard focus goes to the heading of the list, which stays.
    focusWant = { id: id, act: "head" };
    renderPhones(current.devices || []);
    fetch(url("/api/revoke"), {
      method: "POST", cache: "no-store",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: id })
    }).then(function (r) {
      // 404 = it is already gone (revoked elsewhere): the list is read again below either way
      if (!r.ok && r.status !== 404) throw new Error(String(r.status));
      phonesMsg(T.revoked, REVOKED_MSG_MS);
    }).catch(function () {
      phonesMsg(T.revoke_failed);
      focusWant = { id: id, act: "revoke" }; // it is still there: back to its button
    }).then(function () {
      busyId = null;
      confirmingId = null;
      poll();
    });
  }

  function render(s) {
    current = s;
    var p = s.pairing;
    var showQR = p.open && !s.no_address;
    $("qr-box").hidden = !showQR;
    $("uri").value = showQR ? p.uri : "";
    $("uri").disabled = !showQR;
    $("copy").disabled = !showQR;
    if (showQR) {
      if (serial !== p.serial) {
        serial = p.serial;
        $("qr").src = url("/qr.svg") + "&s=" + encodeURIComponent(String(p.serial));
      }
      expiresAt = performance.now() + p.expires_in * 1000;
    } else {
      serial = null;
      $("qr").removeAttribute("src");
      $("remaining").textContent = "";
      setExpired(false);
    }
    var msg = "";
    if (s.no_address) msg = T.no_address;
    else if (s.addr_changed) msg = T.addr_changed;
    else if (!p.open) msg = s.paired > 0 ? T.closed_paired : T.closed_idle;
    $("pair-msg").textContent = msg;
    $("renew").disabled = false;

    var a = aceView(s.ace);
    $("ace-state").textContent = a.state;
    $("ace-hint").textContent = a.hint;
    $("ace-dot").className = "dot " + a.dot;
    $("phones-count").textContent = fill(T.phones_count, { n: s.devices_error ? "?" : s.paired });
    renderPhones(s.devices || []);
    $("footer").textContent = T["mdns_" + (s.mdns || "off")] || "";
    tick();
  }

  function lost() {
    if (stopped) return;
    $("stopped").textContent = T.lost;
  }

  function poll() {
    if (stopped) return;
    fetch(url("/api/state"), { cache: "no-store" })
      .then(function (r) { if (!r.ok) throw new Error(String(r.status)); return r.json(); })
      .then(function (s) {
        if (stopped) return; // an answer that was on its way must not wipe "stopped"
        $("stopped").textContent = "";
        render(s);
      })
      .catch(lost);
  }

  function post(path) {
    return fetch(url(path), { method: "POST", cache: "no-store" });
  }

  $("renew").addEventListener("click", function () {
    $("renew").disabled = true;
    post("/api/pair")
      .then(function (r) { if (!r.ok) throw new Error(String(r.status)); poll(); })
      .catch(function () { $("pair-msg").textContent = T.renew_failed; $("renew").disabled = false; });
  });

  $("copy").addEventListener("click", function () {
    var text = $("uri").value;
    function done(ok) { $("pair-msg").textContent = ok ? T.copied : T.copy_failed; }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () { done(true); }, function () { $("uri").select(); done(false); });
    } else {
      $("uri").select();
      done(false);
    }
  });

  $("stop").addEventListener("click", function () {
    $("stop").disabled = true;
    post("/api/stop").then(function (r) {
      // 403: this tab belongs to an earlier run; the relay that runs now has not stopped
      if (!r.ok) throw new Error(String(r.status));
      stopped = true;
      clearInterval(timer);
      $("stopped").textContent = T.stopped;
      $("renew").disabled = true;
      $("copy").disabled = true;
    }).catch(function () { $("stop").disabled = false; lost(); });
  });

  poll();
  timer = setInterval(function () { poll(); }, 3000);
  setInterval(tick, 1000);
})();
