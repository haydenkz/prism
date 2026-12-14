(() => {
  'use strict';

  const $ = (selector, root = document) => root.querySelector(selector);

  const form = $('#composer');
  const urlInput = $('#url');
  const urlClear = $('#url-clear');
  const fileInput = $('#file');
  const source = $('#source');
  const options = $('#options');
  const errorBox = $('#form-error');
  const uploadBar = $('#upload-bar');
  const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)');

  let file = null;          // the chosen File, if any
  let fileUrl = null;       // object URL used to preview it
  let facts = {};           // what is known about the file, for the line under its name
  let cropper = null;
  let trimmer = null;
  let detectRequest = null; // AbortController of the newest /detect call
  let lookupRequest = null; // AbortController of the newest /lookup call
  let uploading = false;
  let looking = false;      // a link is being looked up
  let uploaded = null;      // fraction of the upload sent, null when not uploading
  let dragging = false;     // a file is being dragged over the page

  // ── Helpers ────────────────────────────────────────────

  const clamp = (value, low, high) => Math.min(Math.max(value, low), high);

  function debounce(fn, ms) {
    let timer;
    const debounced = (...args) => {
      clearTimeout(timer);
      timer = setTimeout(fn, ms, ...args);
    };
    debounced.cancel = () => clearTimeout(timer);
    return debounced;
  }

  function formatBytes(n) {
    if (n < 1024) return `${n} B`;
    const units = ['KB', 'MB', 'GB', 'TB'];
    let value = n;
    let unit = -1;
    do { value /= 1024; unit++; } while (value >= 1024 && unit < units.length - 1);
    return `${value >= 100 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`;
  }

  // Seconds as "m:ss" or "h:mm:ss". Tenths are shown when they are not zero,
  // or always with { tenths: true }.
  function formatTime(seconds, { tenths = false } = {}) {
    const total = Math.round(seconds * 10);
    const whole = Math.floor(total / 10);
    const h = Math.floor(whole / 3600);
    const m = Math.floor(whole / 60) % 60;
    const s = String(whole % 60).padStart(2, '0');
    const head = h > 0 ? `${h}:${String(m).padStart(2, '0')}:${s}` : `${m}:${s}`;
    return tenths || total % 10 ? `${head}.${total % 10}` : head;
  }

  // "90", "1:30", "1:30.5" or "1:02:03" as seconds; null when it is none of those.
  function parseTime(text) {
    const parts = text.trim().replace(',', '.').split(':');
    if (parts.length > 3 || parts.some((part) => !/^\d+(\.\d+)?$/.test(part))) return null;
    return parts.reduce((total, part) => total * 60 + Number(part), 0);
  }

  function el(tag, className, ...children) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    node.append(...children);
    return node;
  }

  function icon(name) {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('class', 'icon');
    const use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
    use.setAttribute('href', `#i-${name}`);
    svg.append(use);
    return svg;
  }

  // Resolves when target fires the event, rejects on its error event or after a while.
  function once(target, type, ms = 8000) {
    return new Promise((resolve, reject) => {
      const done = (fn, value) => {
        clearTimeout(timer);
        target.removeEventListener(type, ok);
        target.removeEventListener('error', fail);
        fn(value);
      };
      const ok = (event) => done(resolve, event);
      const fail = () => done(reject, new Error(`${type} failed`));
      const timer = setTimeout(fail, ms);
      target.addEventListener(type, ok);
      target.addEventListener('error', fail);
    });
  }

  function showError(message) {
    errorBox.textContent = message;
    errorBox.hidden = false;
  }

  function clearError() {
    errorBox.hidden = true;
    errorBox.textContent = '';
  }

  // Runs a change to the form and glides its height from the old to the new
  // size, so the page never jumps when options appear or go away.
  function morph(update) {
    const from = form.getBoundingClientRect().height;
    update();
    form.getAnimations().filter((a) => a.id === 'morph').forEach((a) => a.cancel());
    form.style.overflow = '';
    const to = form.getBoundingClientRect().height;
    if (reducedMotion.matches || Math.abs(from - to) < 2) return;
    form.style.overflow = 'clip';
    const glide = form.animate({ height: [`${from}px`, `${to}px`] }, { duration: 340, easing: 'cubic-bezier(0.2, 0, 0, 1)' });
    glide.id = 'morph';
    glide.finished.then(() => { form.style.overflow = ''; }, () => {});
  }

  const kindOf = () => $('.options', options)?.dataset.kind ?? '';

  // ── Hero ───────────────────────────────────────────────

  // The light at the top of the page is the status display. Nothing in it
  // ever changes size or place: the ray, the prism and the fan of colour stay
  // where they are, and what is going on shows in the light itself. It gets
  // brighter as a job gets further, pulses travel along it while work is
  // being done, and the colours start out pale and deepen towards the end.
  // Every one of those is a number that eases towards a target, so whatever
  // happens the picture moves as one.
  const hero = (() => {
    const canvas = $('#light');
    const stage = $('#stage');
    const status = $('#hero-status');
    const root = document.documentElement;

    // The scene, in CSS pixels at full size, measured from the middle of the
    // prism with y pointing down.
    const A = [0, -57], B = [-66, 57], C = [66, 57];
    const along = (from, to, t) => [from[0] + (to[0] - from[0]) * t, from[1] + (to[1] - from[1]) * t];
    const turn = (degrees) => [Math.cos(degrees * Math.PI / 180), Math.sin(degrees * Math.PI / 180)];
    const ENTRY = along(B, A, 0.56);       // the white ray meets the glass here
    const RED = along(A, C, 0.44);         // red leaves it here,
    const VIOLET = along(A, C, 0.58);      // violet here
    const RAY = turn(-7);                  // the way each of them is heading
    const RED_WAY = turn(5.5);
    const VIOLET_WAY = turn(18.5);
    // Followed backwards, the red and violet rays cross at one point; every
    // colour in between fans out from it.
    const SOURCE = (() => {
      const det = RED_WAY[1] * VIOLET_WAY[0] - RED_WAY[0] * VIOLET_WAY[1];
      const dx = VIOLET[0] - RED[0], dy = VIOLET[1] - RED[1];
      const a = (dy * VIOLET_WAY[0] - dx * VIOLET_WAY[1]) / det;
      return [RED[0] + a * RED_WAY[0], RED[1] + a * RED_WAY[1]];
    })();
    const angle = (from, to) => Math.atan2(to[1] - from[1], to[0] - from[0]);
    const vec = (v) => `vec2(${v[0].toFixed(4)}, ${v[1].toFixed(4)})`;

    const VERTEX = 'attribute vec2 corner; void main() { gl_Position = vec4(corner, 0., 1.); }';
    const FRAGMENT = `
precision highp float;

uniform vec2 uSize;     // the canvas, in CSS pixels
uniform float uRatio;   // device pixels per CSS pixel
uniform vec2 uCentre;   // the middle of the prism, in CSS pixels
uniform float uUnit;    // CSS pixels per unit of the scene
uniform float uTime;    // drifts slowly, always
uniform float uTravel;  // phase of the pulses running through
uniform float uReveal;  // 0 to 1 as the light first arrives
uniform float uRay, uFill, uEnergy, uSat, uFlow, uTrip;

const vec2 A = ${vec(A)}, B = ${vec(B)}, C = ${vec(C)};
const vec2 ENTRY = ${vec(ENTRY)}, RED = ${vec(RED)}, VIOLET = ${vec(VIOLET)}, SOURCE = ${vec(SOURCE)};
const vec2 RAY = ${vec(RAY)};
const vec2 FACE = ${vec(turn(-30))};   // points straight out of the right face
const vec2 FAN = ${vec([angle(SOURCE, RED), angle(SOURCE, VIOLET)])};
const vec2 WEDGE = ${vec([angle(ENTRY, RED), angle(ENTRY, VIOLET)])};
const float GLASS = 62.;               // how far the light goes inside the prism

float hash(vec2 p) {
  p = fract(p * vec2(123.34, 456.21));
  p += dot(p, p + 45.32);
  return fract(p.x * p.y);
}
float noise(vec2 p) {
  vec2 i = floor(p), f = fract(p);
  f = f * f * (3. - 2. * f);
  return mix(mix(hash(i), hash(i + vec2(1., 0.)), f.x), mix(hash(i + vec2(0., 1.)), hash(i + vec2(1., 1.)), f.x), f.y);
}
float fbm(vec2 p) { return noise(p) * .5 + noise(p * 2.03 + 7.1) * .3 + noise(p * 4.01 + 13.7) * .2; }

// 0 is red, 1 is violet, and everything between runs together smoothly.
vec3 spectrum(float u) {
  u = clamp(u, 0., 1.) * 6.;
  vec3 c = mix(vec3(.98, .15, .14), vec3(.98, .44, .08), clamp(u, 0., 1.));
  c = mix(c, vec3(.98, .80, .14), clamp(u - 1., 0., 1.));
  c = mix(c, vec3(.18, .82, .42), clamp(u - 2., 0., 1.));
  c = mix(c, vec3(.11, .70, .94), clamp(u - 3., 0., 1.));
  c = mix(c, vec3(.22, .38, .96), clamp(u - 4., 0., 1.));
  return mix(c, vec3(.58, .26, .95), clamp(u - 5., 0., 1.));
}

float triangle(vec2 p) {
  vec2 e0 = B - A, e1 = C - B, e2 = A - C;
  vec2 v0 = p - A, v1 = p - B, v2 = p - C;
  vec2 q0 = v0 - e0 * clamp(dot(v0, e0) / dot(e0, e0), 0., 1.);
  vec2 q1 = v1 - e1 * clamp(dot(v1, e1) / dot(e1, e1), 0., 1.);
  vec2 q2 = v2 - e2 * clamp(dot(v2, e2) / dot(e2, e2), 0., 1.);
  float s = sign(e0.x * e2.y - e0.y * e2.x);
  vec2 d = min(min(vec2(dot(q0, q0), s * (v0.x * e0.y - v0.y * e0.x)),
                   vec2(dot(q1, q1), s * (v1.x * e1.y - v1.y * e1.x))),
                   vec2(dot(q2, q2), s * (v2.x * e2.y - v2.y * e2.x)));
  return -sqrt(d.x) * sign(d.y);
}

// A soft pulse at a point along the light's path (0 is where it enters the glass).
float pulse(float l) { return pow(max(.5 + .5 * sin(.021 * l - uTravel * 6.2832), 0.), 5.); }

vec3 filmic(vec3 x) {
  return clamp((x * (2.51 * x + .03)) / (x * (2.43 * x + .59) + .14), 0., 1.);
}

void main() {
  vec2 css = vec2(gl_FragCoord.x, uSize.y * uRatio - gl_FragCoord.y) / uRatio;
  vec2 p = (css - uCentre) / uUnit;

  float runway = (uCentre.x / uUnit + ENTRY.x) / RAY.x;
  float front = mix(-runway, 2.8 * runway + 960., uReveal);
  float power = uEnergy * (1. - .55 * uTrip);

  // The glass.
  float sd = triangle(p) - 1.;
  float inside = 1. - smoothstep(-.65, .65, sd);
  float rim = exp(-sd * sd / .48);
  float facet = smoothstep(-64., 64., p.x * .38 - p.y * .6);
  float body = inside * (.022 + .042 * (1. - smoothstep(-57., 57., p.y)) + .028 * facet + .05 * exp(min(sd, 0.) / 7.5));

  // The white ray coming in.
  vec2 qe = p - ENTRY;
  float left = -dot(qe, RAY);
  float off = abs(qe.x * RAY.y - qe.y * RAY.x);
  float near = left > 0. ? off : length(qe);
  float gone = min((runway - left) / runway, 1.);
  float lit = mix(.15, 1., 1. - smoothstep(uFill * 1.1 - .1, uFill * 1.1, gone));
  float beat = pulse(-left);
  float rayMask = uRay * lit * smoothstep(0., .32, gone) * (1. - smoothstep(front - 160., front, -left));
  float ray = rayMask
    * (exp(-off * off / .48) * (1.55 + uFlow * .9 * beat) * smoothstep(-.8, .8, left)
       + (.2 * exp(-near * near / 32.) + .05 * exp(-near / 24.)) * (1. + uFlow * 3. * beat) * (1. - .75 * inside));

  // The light crossing it, already starting to come apart.
  float ri = length(qe);
  float v = (atan(qe.y, qe.x) - WEDGE.x) / (WEDGE.y - WEDGE.x);
  float sv = (1. + .012 * ri) / max(ri, 1.) / (WEDGE.y - WEDGE.x);
  float shimmer = .68 + .64 * fbm(vec2(v * 4. + uTime * .2, ri * .068 - uTravel * 4.));
  float through = inside * smoothstep(-sv, sv, v) * (1. - smoothstep(1. - sv, 1. + sv, v))
    * (.5 + 1.12 / (1. + ri / 26.)) * shimmer * (1. + uFlow * .85 * pulse(ri))
    * (1. - smoothstep(front - 60., front, ri));
  vec3 throughTint = mix(vec3(1., .99, .97), spectrum(v) * 1.3, .72 * smoothstep(4., 58., ri) * (.25 + .75 * uSat));

  // Faint internal reflection towards the base of the glass.
  vec2 leave = (RED + VIOLET) * .5;
  vec2 qb = p - leave;
  vec2 bounceDir = normalize(vec2(-.58, .81));
  float bd = dot(qb, bounceDir);
  float bdp = max(bd, 0.);
  float boff = abs(qb.x * bounceDir.y - qb.y * bounceDir.x);
  float bounce = inside * smoothstep(-2., 6., bd) * exp(-boff * boff / (4.5 + bdp * .22)) * exp(-bdp / 54.)
    * (1. - smoothstep(front - 50., front, GLASS + bdp)) * .16 * power;

  // The colours leaving.
  vec2 qf = p - SOURCE;
  float rf = max(length(qf), 1.);
  float u = (atan(qf.y, qf.x) - FAN.x) / (FAN.y - FAN.x);
  float past = dot(p - A, FACE);
  float s = max(past / max(dot(qf / rf, FACE), .25), 0.);
  float beyond = smoothstep(-.6, .6, past);
  float sf = (1.3 + .03 * s) / rf / (FAN.y - FAN.x);
  float sb = (9.5 + .105 * s) / rf / (FAN.y - FAN.x);
  float reach = beyond / (1. + s / 225.) * (1. - smoothstep(front - 220., front, GLASS + s));
  float streaks = .66 + .66 * fbm(vec2(u * 7. + 3., uTime * .06)) + .1 * (noise(vec2(u * 46., uTime * .05)) - .5);
  float fan = reach * smoothstep(-sf, sf, u) * (1. - smoothstep(1. - sf, 1. + sf, u))
    * streaks * (1. + uFlow * .7 * pulse(GLASS + s));
  float glow = reach * smoothstep(-sb, sb, u) * (1. - smoothstep(1. - sb, 1. + sb, u));

  vec3 hue = spectrum(u);
  float apart = (.14 + .86 * uSat) * mix(.25, 1., smoothstep(-10., 125., s));
  vec3 fanTint = mix(vec3(.64), hue, apart);

  // Where the light meets the glass it flares slightly.
  float de = length(p - ENTRY), dl = length(p - leave);
  float entryReady = 1. - smoothstep(front - 40., front, 0.);
  float exitReady = 1. - smoothstep(front - 40., front, GLASS);
  float flare = uRay * (.9 * exp(-de / 3.2) + .1 * exp(-de / 24.)) * entryReady
    + power * (.5 * exp(-dl / 5.8) + .12 * exp(-dl / 38.)) * exitReady;
  float halation = (uRay * exp(-de / 26.) * entryReady + power * exp(-dl / 34.) * exitReady) * .055;

  vec3 col = vec3(.011 * exp(-length(p) / 180.) * (1. + power));
  col += ray * vec3(1., .99, .97);
  col += body + inside * power * .026;
  col += through * throughTint * (.3 + .85 * power);
  col += bounce * vec3(.86, .90, .96);
  col += fan * fanTint * power * 1.72;
  col += glow * mix(vec3(.5), hue, .8 * apart) * power * .32;
  col += flare * vec3(.98, .98, 1.);
  col += halation * vec3(1., .32, .16);
  col += rim * mix(vec3(1.45 + .45 * power), vec3(2.1, .65, .70), uTrip);

  col = filmic(col * 1.15);
  float lum = dot(col, vec3(.299, .587, .114));
  col = mix(col, lum * vec3(1.25, .4, .42), uTrip * .7);
  col *= 1. - smoothstep(uSize.y - 190., uSize.y - 6., css.y);
  col += (hash(gl_FragCoord.xy + fract(uTime * 7.3) * 113.) - .5) * (1.6 / 255. + .048 * lum);
  gl_FragColor = vec4(max(col, 0.), 1.);
}`;

    const now = { ray: 0.62, fill: 1, energy: 0.44, sat: 1, flow: 0, trip: 0, reveal: 0 };
    const goal = { ray: 0.62, fill: 1, energy: 0.44, sat: 1, flow: 0 };
    const pace = { ray: 3.2, fill: 9, energy: 2.6, sat: 2.2, flow: 2.8 };
    let gl = null;
    let uniform = {};
    let size = [1, 1], ratio = 1, centre = [0, 0], unit = 1;
    let time = 0, travel = 0, revealed = 0;
    let frame = 0, last = 0, drawn = 0, shown = '';
    let onScreen = true;
    let statusTimer = 0, holdUntil = 0;

    function build() {
      gl = canvas.getContext('webgl', { alpha: false, antialias: false, powerPreference: 'low-power' });
      if (!gl) return false;
      const program = gl.createProgram();
      for (const [type, text] of [[gl.VERTEX_SHADER, VERTEX], [gl.FRAGMENT_SHADER, FRAGMENT]]) {
        const shader = gl.createShader(type);
        gl.shaderSource(shader, text);
        gl.compileShader(shader);
        if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) {
          console.warn('prism: light shader:', gl.getShaderInfoLog(shader));
          return false;
        }
        gl.attachShader(program, shader);
      }
      gl.linkProgram(program);
      if (!gl.getProgramParameter(program, gl.LINK_STATUS)) return false;
      gl.useProgram(program);
      gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
      gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
      const corner = gl.getAttribLocation(program, 'corner');
      gl.enableVertexAttribArray(corner);
      gl.vertexAttribPointer(corner, 2, gl.FLOAT, false, 0, 0);
      uniform = {};
      for (const name of ['Size', 'Ratio', 'Centre', 'Unit', 'Time', 'Travel', 'Reveal', 'Ray', 'Fill', 'Energy', 'Sat', 'Flow', 'Trip']) {
        uniform[name] = gl.getUniformLocation(program, 'u' + name);
      }
      return true;
    }

    function measure() {
      const box = canvas.getBoundingClientRect();
      const spot = stage.getBoundingClientRect();
      if (!gl || box.width === 0) return;
      // Light is soft, so past a point more pixels only cost.
      ratio = Math.min(devicePixelRatio || 1, 2, Math.sqrt(3.2e6 / (box.width * box.height)));
      size = [box.width, box.height];
      canvas.width = Math.round(box.width * ratio);
      canvas.height = Math.round(box.height * ratio);
      ratio = canvas.height / box.height;
      centre = [spot.left + spot.width / 2 - box.left, spot.top + spot.height / 2 - box.top];
      unit = spot.width / 132;
      gl.viewport(0, 0, canvas.width, canvas.height);
    }

    function draw() {
      if (!gl) return;
      gl.uniform2f(uniform.Size, size[0], size[1]);
      gl.uniform1f(uniform.Ratio, ratio);
      gl.uniform2f(uniform.Centre, centre[0], centre[1]);
      gl.uniform1f(uniform.Unit, unit);
      gl.uniform1f(uniform.Time, time);
      gl.uniform1f(uniform.Travel, travel % 1);
      gl.uniform1f(uniform.Reveal, now.reveal);
      gl.uniform1f(uniform.Ray, now.ray);
      gl.uniform1f(uniform.Fill, now.fill);
      gl.uniform1f(uniform.Energy, now.energy);
      gl.uniform1f(uniform.Sat, now.sat);
      gl.uniform1f(uniform.Flow, now.flow);
      gl.uniform1f(uniform.Trip, now.trip);
      gl.drawArrays(gl.TRIANGLES, 0, 3);

      // The form's top edge catches the same light.
      const spill = (now.energy * now.reveal).toFixed(2);
      if (spill !== shown) form.style.setProperty('--light', shown = spill);
    }

    function quiet() {
      return now.reveal === 1 && now.flow < 0.02 && now.trip < 0.01 &&
        Object.keys(goal).every((key) => Math.abs(goal[key] - now[key]) < 0.004);
    }

    function step(stamp) {
      frame = 0;
      const dt = Math.min((stamp - last) / 1000, 0.05);
      last = stamp;
      time += dt * (0.5 + 0.7 * now.flow);
      travel += dt * (0.1 + 0.8 * now.flow);
      for (const key in goal) now[key] += (goal[key] - now[key]) * (1 - Math.exp(-dt * pace[key]));
      now.trip *= Math.exp(-dt * 1.7);
      if (now.reveal < 1) {
        revealed = Math.min(revealed + dt / 1.9, 1);
        now.reveal = revealed < 0.5 ? 4 * revealed ** 3 : 1 - (-2 * revealed + 2) ** 3 / 2;
      }
      // At rest the light only drifts, and film's 24 frames a second are plenty for that.
      if (!quiet() || stamp - drawn > 40) {
        drawn = stamp;
        draw();
      }
      wake();
    }

    function wake() {
      if (!gl) return;
      if (reducedMotion.matches) {
        Object.assign(now, goal, { trip: 0, reveal: 1 });
        draw();
      } else if (!frame && onScreen) {
        if (!last || performance.now() - last > 200) last = performance.now();
        frame = requestAnimationFrame(step);
      }
    }

    function start() {
      if (!build()) {
        gl = null;
        root.classList.add('no-light');
        return;
      }
      measure();
      root.classList.remove('no-light');
      root.classList.add('has-light');
      wake();
    }

    // Shows a line under the name. A brief one ("Done") keeps its moment
    // even if the page goes quiet right after.
    function say(text, { briefly = false } = {}) {
      if (text === '' && performance.now() < holdUntil) return;
      clearTimeout(statusTimer);
      holdUntil = 0;
      if (text) status.textContent = text;
      status.classList.toggle('is-shown', text !== '');
      if (briefly) {
        holdUntil = performance.now() + 2600;
        statusTimer = setTimeout(() => status.classList.remove('is-shown'), 2600);
      }
    }

    start();
    if (gl) {
      new ResizeObserver(() => { measure(); draw(); }).observe(document.body);
      new IntersectionObserver(([entry]) => { onScreen = entry.isIntersecting; wake(); }).observe(canvas);
      reducedMotion.addEventListener('change', wake);
      // The browser can take the drawing surface away (a driver reset, say)
      // and hand it back later; the still picture covers the gap.
      canvas.addEventListener('webglcontextlost', (event) => {
        event.preventDefault();
        cancelAnimationFrame(frame);
        frame = 0;
        gl = null;
        root.classList.replace('has-light', 'no-light');
      });
      canvas.addEventListener('webglcontextrestored', start);
    }

    return {
      // ray: how bright the light coming in is; fill: how much of the way it
      // has come; energy: how bright the light going out is; sat: how far the
      // colours have separated; flow: how busy it looks. All 0 to 1.
      set(target) {
        Object.assign(goal, target);
        wake();
      },
      celebrate() {
        say('Done', { briefly: true });
      },
      stumble() {
        now.trip = 1;
        say('Failed', { briefly: true });
        wake();
      },
      say,
    };
  })();

  // Works out what the light should be doing from everything going on.
  function syncHero() {
    const active = [...document.querySelectorAll('#jobs .job[data-state="queued"], #jobs .job[data-state="running"]')];
    if (dragging) {
      hero.set({ ray: 1, fill: 1, energy: 0.62, sat: 1, flow: 0.45 });
      hero.say('Drop it');
    } else if (uploaded !== null) {
      hero.set({ ray: 1, fill: uploaded, energy: 0.44, sat: 1, flow: 0.3 });
      hero.say(`Uploading ${Math.floor(uploaded * 100)}%`);
    } else if (active.length > 0) {
      const known = active.filter((job) => job.dataset.state === 'queued' || job.dataset.progress !== '');
      const progress = known.reduce((sum, job) => sum + Number(job.dataset.progress || 0), 0) / (known.length || 1) / 100;
      const unsure = known.length === 0;
      hero.set({ ray: 1, fill: 1, energy: unsure ? 0.8 : 0.58 + 0.42 * progress, sat: unsure ? 0.55 : 0.08 + 0.92 * progress ** 1.3, flow: 1 });
      const what = active.length === 1
        ? (active[0].querySelector('.job-status')?.textContent.replace('…', '') || 'Working')
        : `${active.length} jobs`;
      const waiting = active.every((job) => job.dataset.state === 'queued');
      hero.say(unsure || waiting ? what : `${what} · ${Math.round(progress * 100)}%`);
    } else if (looking) {
      hero.set({ ray: 0.9, fill: 1, energy: 0.52, sat: 1, flow: 0.6 });
      hero.say('Looking up the link');
    } else {
      hero.set({ ray: 0.62, fill: 1, energy: 0.44, sat: 1, flow: 0 });
      hero.say('');
    }
  }

  // ── Options panel ──────────────────────────────────────

  // The server decides what can be done with a link or a file and answers
  // with the options as HTML. Only the newest answer is used.
  async function detect(params) {
    detectRequest?.abort();
    const request = detectRequest = new AbortController();
    try {
      const response = await fetch('/detect', { method: 'POST', body: new URLSearchParams(params), signal: request.signal });
      const html = await response.text();
      if (request.signal.aborted) return false;
      if (!response.ok) {
        setOptions('');
        showError(html.trim() || 'Something went wrong.');
        return false;
      }
      clearError();
      // Still a link while it is being edited: keep the choices already made.
      const stillLink = !file && kindOf() === 'link' && html.includes('data-kind="link"');
      if (!stillLink) setOptions(html);
      return true;
    } catch (err) {
      if (err.name !== 'AbortError') showError("Can't reach the server. Is it still running?");
      return false;
    }
  }

  function teardown() {
    trimmer?.destroy();
    trimmer = null;
    cropper?.destroy();
    cropper = null;
  }

  function setOptions(html) {
    morph(() => {
      teardown();
      options.innerHTML = html;
      const kind = kindOf();
      form.dataset.mode = file ? 'file' : kind === 'link' ? 'link' : 'idle';
      if (!file && kind !== 'link') source.hidden = true;
    });
    syncFormat();
    if (file) setupFile(kindOf());
  }

  // Shows the hint for the selected format and the rows that only apply to it.
  function syncFormat() {
    const selected = $('input[name="format"]:checked', options);
    const hint = $('#format-hint', options);
    if (hint) hint.textContent = selected?.dataset.hint ?? '';
    for (const row of options.querySelectorAll('[data-for]')) {
      row.hidden = !selected || !row.dataset.for.split(' ').includes(selected.value);
    }
  }

  options.addEventListener('change', (event) => {
    const target = event.target;
    if (target.name === 'format') morph(syncFormat);
    else if (target.id === 'crop-toggle') toggleCrop(target.checked);
    else if (target.name === 'aspect') cropper?.setAspectRatio(target.value ? Number(target.value) : NaN);
  });

  // ── Link ───────────────────────────────────────────────

  const detectLink = debounce(async () => {
    const value = urlInput.value.trim();
    if (await detect({ url: value }) && kindOf() === 'link') lookup(value);
    else stopLookup();
  }, 300);

  function stopLookup() {
    lookupRequest?.abort();
    lookupRequest = null;
    looking = false;
    syncHero();
  }

  // Asks the server what is behind the link, to show its title and thumbnail.
  // The options are usable while this is still running.
  async function lookup(value) {
    lookupRequest?.abort();
    const request = lookupRequest = new AbortController();

    looking = true;
    syncHero();
    morph(() => {
      source.replaceChildren(
        el('span', 'source-thumb source-thumb-wide skeleton'),
        el('span', 'source-text', el('span', 'skeleton'), el('span', 'skeleton')),
      );
      source.hidden = false;
    });

    try {
      const response = await fetch('/lookup', { method: 'POST', body: new URLSearchParams({ url: value }), signal: request.signal });
      const html = await response.text();
      if (request.signal.aborted) return;
      if (!response.ok) {
        setOptions('');
        showError(html.trim() || 'That link could not be opened.');
        return;
      }
      morph(() => {
        source.innerHTML = html;
        const title = $('#link-title-field', options);
        if (title) title.value = $('#link-title', source)?.textContent ?? '';
      });
    } catch (err) {
      if (err.name !== 'AbortError') morph(() => { source.hidden = true; });
    } finally {
      if (lookupRequest === request) {
        looking = false;
        syncHero();
      }
    }
  }

  function onLinkInput() {
    const value = urlInput.value.trim();
    urlClear.hidden = value === '';
    if (value === '') {
      reset();
      return;
    }
    detectLink();
  }

  function setLink(value) {
    dropFile();
    urlInput.value = value;
    urlClear.hidden = false;
    detectLink.cancel();
    detectLink();
  }

  urlInput.addEventListener('input', onLinkInput);
  urlClear.addEventListener('click', () => {
    reset();
    urlInput.focus();
  });

  // ── File ───────────────────────────────────────────────

  function objectUrl() {
    fileUrl ??= URL.createObjectURL(file);
    return fileUrl;
  }

  function setFile(chosen) {
    detectLink.cancel();
    stopLookup();
    releaseFile();
    file = chosen;
    if (fileInput.files[0] !== chosen) {
      const transfer = new DataTransfer();
      transfer.items.add(chosen);
      fileInput.files = transfer.files;
    }
    urlInput.value = '';
    urlClear.hidden = true;
    clearError();

    const ext = chosen.name.includes('.') ? chosen.name.split('.').pop().toUpperCase() : '';
    facts = { type: ext };
    const remove = el('button', 'icon-btn', icon('x'));
    remove.type = 'button';
    remove.setAttribute('aria-label', 'Remove the file');
    remove.addEventListener('click', reset);

    morph(() => {
      teardown();
      options.replaceChildren();
      source.replaceChildren(
        el('span', 'source-thumb', icon('file')),
        el('span', 'source-text', el('span', 'source-name', chosen.name), el('span', 'source-meta')),
        remove,
      );
      source.hidden = false;
      form.dataset.mode = 'file';
      describeFile();
    });
    detect({ filename: chosen.name, mime: chosen.type, size: chosen.size });
  }

  function describeFile(update = {}) {
    if (!file) return;
    Object.assign(facts, update);
    const meta = $('.source-meta', source);
    if (meta) meta.textContent = [facts.type, facts.size, facts.length, formatBytes(file.size)].filter(Boolean).join(' · ');
  }

  function setThumb(node) {
    $('.source-thumb', source)?.replaceChildren(node);
  }

  // Wires the preview that the options for a file come with.
  function setupFile(kind) {
    const ext = facts.type;
    if (kind) describeFile({ type: ext ? `${ext} ${kind}` : kind });

    if (kind === 'image') {
      setThumb(icon('image'));
      const chosen = file;
      inspectImageMetadata(chosen);
      const image = $('#crop-image', options);
      image.addEventListener('load', () => {
        describeFile({ size: `${image.naturalWidth} × ${image.naturalHeight}` });
        const thumb = new Image();
        thumb.alt = '';
        thumb.src = objectUrl();
        setThumb(thumb);
      }, { once: true });
      // HEIC, TIFF and friends convert fine but can't be shown here.
      image.addEventListener('error', () => morph(() => {
        $('#viewer', options).hidden = true;
        $('#crop-toggle', options).closest('.row').hidden = true;
      }), { once: true });
      image.src = objectUrl();
      return;
    }
    if (kind !== 'video' && kind !== 'audio') return;

    setThumb(icon(kind));
    const media = $('#media', options);
    const unavailable = () => morph(() => {
      trimmer?.destroy();
      trimmer = createTrimmer({ duration: 0 });
    });
    media.addEventListener('loadedmetadata', () => {
      if (!Number.isFinite(media.duration) || media.duration <= 0) return unavailable();
      const update = { length: formatTime(Math.floor(media.duration)) };
      if (media.videoWidth) {
        update.size = `${media.videoWidth} × ${media.videoHeight}`;
        // The frame takes the picture's own shape, so nothing is boxed in.
        const viewer = $('#viewer', options);
        const shape = `${media.videoWidth} / ${media.videoHeight}`;
        if (viewer && media.videoWidth * 9 !== media.videoHeight * 16) morph(() => viewer.style.setProperty('--shape', shape));
      }
      describeFile(update);
      // An audio-only file with a video extension still gets a waveform.
      const strip = kind === 'video' && media.videoWidth ? 'film' : 'wave';
      trimmer = createTrimmer({ media, duration: media.duration, strip });
    }, { once: true });
    media.addEventListener('error', unavailable, { once: true });
    media.src = objectUrl();
  }

  function releaseFile() {
    teardown();
    if (fileUrl) URL.revokeObjectURL(fileUrl);
    fileUrl = null;
    file = null;
    facts = {};
  }

  function dropFile() {
    if (!file) return;
    releaseFile();
    fileInput.value = '';
  }

  function reset() {
    detectLink.cancel();
    detectRequest?.abort();
    stopLookup();
    dropFile();
    urlInput.value = '';
    urlClear.hidden = true;
    clearError();
    setOptions('');
  }

  fileInput.addEventListener('change', () => {
    if (fileInput.files[0]) setFile(fileInput.files[0]);
  });

  // ── EXIF & metadata inspection ─────────────────────────

  const ascii = (bytes, start, len) => {
    let out = '';
    for (let i = start, end = Math.min(bytes.length, start + len); i < end; i++) {
      const c = bytes[i];
      if (c === 0) break;
      out += String.fromCharCode(c);
    }
    return out.trim();
  };

  function parseTiff(view, bytes, start, end) {
    if (end - start < 8) return {};
    const endian = view.getUint16(start, false);
    const le = endian === 0x4949;
    if (!le && endian !== 0x4d4d) return {};
    if (view.getUint16(start + 2, le) !== 42) return {};

    const u16 = (o) => view.getUint16(o, le);
    const u32 = (o) => view.getUint32(o, le);
    const typeSize = [0, 1, 1, 2, 4, 8, 1, 1, 2, 4, 8, 4, 8];

    function readValue(type, count, valOff) {
      const unit = typeSize[type];
      if (!unit || count === 0 || count > 4096) return null;
      const total = unit * count;
      const offset = total > 4 ? start + u32(valOff) : valOff;
      if (offset < start || offset + total > end) return null;
      if (type === 2) return ascii(bytes, offset, count);
      if (type === 3) return count === 1 ? u16(offset) : Array.from({ length: count }, (_, i) => u16(offset + i * 2));
      if (type === 4) return count === 1 ? u32(offset) : Array.from({ length: count }, (_, i) => u32(offset + i * 4));
      if (type === 5) {
        if (count === 1) return [u32(offset), u32(offset + 4)];
        return Array.from({ length: count }, (_, i) => {
          const d = u32(offset + i * 8 + 4);
          return d ? u32(offset + i * 8) / d : 0;
        });
      }
      if (type === 1 && count === 1) return bytes[offset];
      return null;
    }

    function readIfd(rel) {
      const base = start + rel;
      const tags = new Map();
      if (rel === 0 || base < start || base + 2 > end) return tags;
      const count = Math.min(u16(base), 256);
      for (let i = 0; i < count; i++) {
        const entry = base + 2 + i * 12;
        if (entry + 12 > end) break;
        const tag = u16(entry);
        const type = u16(entry + 2);
        const n = u32(entry + 4);
        const value = readValue(type, n, entry + 8);
        if (value !== null && value !== '') tags.set(tag, value);
      }
      return tags;
    }

    const ifd0 = readIfd(u32(start + 4));
    const exif = typeof ifd0.get(0x8769) === 'number' ? readIfd(ifd0.get(0x8769)) : new Map();
    const gps = typeof ifd0.get(0x8825) === 'number' ? readIfd(ifd0.get(0x8825)) : new Map();
    return { ifd0, exif, gps };
  }

  function formatExif(parsed, extra) {
    const entries = [];
    const { ifd0 = new Map(), exif = new Map(), gps = new Map() } = parsed;
    const str = (m, t) => (typeof m.get(t) === 'string' ? m.get(t) : '');
    const rat = (v) => (Array.isArray(v) && v.length === 2 && v[1] ? v[0] / v[1] : null);
    let hasGps = false;

    const lat = gps.get(0x0002);
    const lon = gps.get(0x0004);
    if (Array.isArray(lat) && lat.length >= 3 && Array.isArray(lon) && lon.length >= 3) {
      const latRef = str(gps, 0x0001) || 'N';
      const lonRef = str(gps, 0x0003) || 'E';
      const latDeg = lat[0] + lat[1] / 60 + lat[2] / 3600;
      const lonDeg = lon[0] + lon[1] / 60 + lon[2] / 3600;
      if (Number.isFinite(latDeg) && Number.isFinite(lonDeg)) {
        hasGps = true;
        entries.push({ label: 'GPS', value: `${latDeg.toFixed(5)}° ${latRef}, ${lonDeg.toFixed(5)}° ${lonRef}`, warn: true });
      }
    }
    const alt = rat(gps.get(0x0006));
    if (alt !== null && Number.isFinite(alt)) {
      const below = gps.get(0x0005) === 1;
      entries.push({ label: 'Altitude', value: `${below ? '−' : ''}${Math.round(alt)} m`, warn: true });
    }

    const make = str(ifd0, 0x010f);
    const model = str(ifd0, 0x0110);
    const camera = make && model && model.toLowerCase().startsWith(make.toLowerCase()) ? model : [make, model].filter(Boolean).join(' ');
    if (camera) entries.push({ label: 'Camera', value: camera });

    const lens = str(exif, 0xa434);
    if (lens) entries.push({ label: 'Lens', value: lens });

    const shot = [];
    const focal = rat(exif.get(0x920a));
    if (focal) shot.push(`${Number(focal.toFixed(1))} mm`);
    const fnum = rat(exif.get(0x829d));
    if (fnum) shot.push(`f/${Number(fnum.toFixed(1))}`);
    const exp = exif.get(0x829a);
    if (Array.isArray(exp) && exp.length === 2 && exp[0] && exp[1]) {
      const s = exp[0] / exp[1];
      shot.push(s >= 1 ? `${Number(s.toFixed(1))} s` : `1/${Math.round(1 / s)} s`);
    }
    const iso = exif.get(0x8827);
    const isoVal = Array.isArray(iso) ? iso[0] : iso;
    if (typeof isoVal === 'number' && isoVal > 0) shot.push(`ISO ${isoVal}`);
    if (shot.length) entries.push({ label: 'Exposure', value: shot.join(' · ') });

    const taken = str(exif, 0x9003) || str(exif, 0x9004) || str(ifd0, 0x0132);
    if (taken) entries.push({ label: 'Captured', value: taken.replace(/^(\d{4}):(\d{2}):(\d{2})/, '$1-$2-$3') });

    const software = str(ifd0, 0x0131);
    if (software) entries.push({ label: 'Software', value: software });

    const artist = str(ifd0, 0x013b);
    if (artist) entries.push({ label: 'Artist', value: artist });

    const copyright = str(ifd0, 0x8298);
    if (copyright) entries.push({ label: 'Copyright', value: copyright });

    const desc = str(ifd0, 0x010e);
    if (desc) entries.push({ label: 'Description', value: desc });

    const orient = ifd0.get(0x0112);
    const orientMap = { 2: 'Flipped H', 3: 'Rotated 180°', 4: 'Flipped V', 5: 'Transposed', 6: 'Rotated 90° CW', 7: 'Transversed', 8: 'Rotated 90° CCW' };
    if (orientMap[orient]) entries.push({ label: 'Orientation', value: orientMap[orient] });

    for (const item of extra) entries.push(item);

    const rawCount = ifd0.size + exif.size + gps.size + extra.length;
    return { entries, hasGps, camera, rawCount };
  }

  function extractImageMetadata(buffer) {
    const bytes = new Uint8Array(buffer);
    const view = new DataView(buffer);
    const extra = [];
    let tiff = {};

    // JPEG
    if (bytes.length >= 4 && bytes[0] === 0xff && bytes[1] === 0xd8) {
      let off = 2;
      let hasXmp = false;
      let hasIptc = false;
      while (off + 4 <= bytes.length && bytes[off] === 0xff) {
        while (off < bytes.length && bytes[off] === 0xff) off++;
        if (off >= bytes.length) break;
        const marker = bytes[off++];
        if (marker === 0xd9 || marker === 0xda) break; // EOI or SOS
        if (off + 2 > bytes.length) break;
        const segLen = view.getUint16(off, false);
        const body = off + 2;
        const segEnd = Math.min(bytes.length, off + segLen);
        if (segLen < 2) break;
        if (marker === 0xe1 && body + 6 <= segEnd && ascii(bytes, body, 6) === 'Exif') {
          tiff = parseTiff(view, bytes, body + 6, segEnd);
        } else if (marker === 0xe1 && body + 29 <= segEnd && ascii(bytes, body, 29).startsWith('http://ns.adobe.com/xap/1.0/')) {
          hasXmp = true;
        } else if (marker === 0xed) {
          hasIptc = true;
        } else if (marker === 0xfe) {
          const comment = ascii(bytes, body, Math.min(200, segEnd - body));
          if (comment) extra.push({ label: 'Comment', value: comment });
        }
        off = segEnd;
      }
      if (hasXmp) extra.push({ label: 'XMP', value: 'Embedded packet' });
      if (hasIptc) extra.push({ label: 'IPTC', value: 'Embedded block' });
    }
    // PNG
    else if (bytes.length >= 8 && bytes[0] === 0x89 && bytes[1] === 0x50 && bytes[2] === 0x4e && bytes[3] === 0x47) {
      let off = 8;
      while (off + 12 <= bytes.length) {
        const len = view.getUint32(off, false);
        const type = ascii(bytes, off + 4, 4);
        const body = off + 8;
        const next = body + len + 4;
        if (next > bytes.length || len > 16 * 1024 * 1024) break;
        if (type === 'eXIf') {
          tiff = parseTiff(view, bytes, body, body + len);
        } else if (type === 'tEXt' && extra.length < 12) {
          const nul = bytes.indexOf(0, body);
          if (nul > body && nul < body + len) {
            const key = ascii(bytes, body, nul - body);
            const val = ascii(bytes, nul + 1, Math.min(180, body + len - nul - 1));
            if (key && val) extra.push({ label: key, value: val });
          }
        } else if (type === 'iTXt' && extra.length < 12) {
          const nul = bytes.indexOf(0, body);
          if (nul > body && nul + 5 < body + len) {
            const key = ascii(bytes, body, nul - body);
            const compressed = bytes[nul + 1];
            if (key === 'XML:com.adobe.xmp') {
              extra.push({ label: 'XMP', value: 'Embedded packet' });
            } else if (key && compressed === 0) {
              // Skip compression flag (1), method (1), language tag (nul), translated keyword (nul).
              const langEnd = bytes.indexOf(0, nul + 3);
              const transEnd = langEnd >= 0 ? bytes.indexOf(0, langEnd + 1) : -1;
              if (transEnd >= 0 && transEnd + 1 < body + len) {
                const val = ascii(bytes, transEnd + 1, Math.min(180, body + len - transEnd - 1));
                if (val) extra.push({ label: key, value: val });
              }
            }
          }
        } else if (type === 'zTXt' && extra.length < 12) {
          const nul = bytes.indexOf(0, body);
          if (nul > body && nul < body + len) {
            const key = ascii(bytes, body, nul - body);
            if (key) extra.push({ label: key, value: 'Compressed text chunk' });
          }
        } else if (type === 'IEND') break;
        off = next;
      }
    }
    // WebP (RIFF....WEBP)
    else if (bytes.length >= 12 && ascii(bytes, 0, 4) === 'RIFF' && ascii(bytes, 8, 4) === 'WEBP') {
      let off = 12;
      while (off + 8 <= bytes.length) {
        const type = ascii(bytes, off, 4);
        const len = view.getUint32(off + 4, true);
        const body = off + 8;
        const next = body + len + (len & 1);
        if (body + len > bytes.length) break;
        if (type === 'EXIF') {
          const tiffStart = ascii(bytes, body, 6) === 'Exif' ? body + 6 : body;
          tiff = parseTiff(view, bytes, tiffStart, body + len);
        } else if (type === 'XMP ') {
          extra.push({ label: 'XMP', value: 'Embedded packet' });
        }
        off = next;
      }
    }
    // Raw TIFF / DNG
    else if (bytes.length >= 8 && ((bytes[0] === 0x49 && bytes[1] === 0x49) || (bytes[0] === 0x4d && bytes[1] === 0x4d))) {
      tiff = parseTiff(view, bytes, 0, bytes.length);
    }

    return formatExif(tiff, extra);
  }

  async function inspectImageMetadata(chosen) {
    const summary = $('#meta-summary', options);
    const inspectBtn = $('#meta-inspect', options);
    const drawer = $('#meta-drawer', options);
    const list = $('#meta-list', options);
    if (!summary || !inspectBtn || !drawer || !list) return;

    try {
      const slice = chosen.size > 10 * 1024 * 1024 ? chosen.slice(0, 2 * 1024 * 1024) : chosen;
      const result = extractImageMetadata(await slice.arrayBuffer());
      if (file !== chosen || !summary.isConnected) return;

      if (result.entries.length === 0 && result.rawCount === 0) {
        summary.textContent = 'No EXIF found';
        inspectBtn.hidden = true;
        return;
      }

      const nodes = [];
      if (result.hasGps) {
        nodes.push(el('span', 'meta-gps', 'GPS'));
      }
      const bits = [];
      if (result.camera) bits.push(result.camera);
      const count = result.entries.length || result.rawCount;
      bits.push(`${count} ${count === 1 ? 'field' : 'fields'}`);
      if (nodes.length) nodes.push(' · ');
      nodes.push(bits.join(' · '));
      summary.replaceChildren(...nodes);

      if (result.entries.length > 0) {
        const items = [];
        for (const entry of result.entries) {
          const dt = el('dt', '', entry.label);
          const dd = el('dd', entry.warn ? 'is-warn' : '', entry.value);
          items.push(dt, dd);
        }
        list.replaceChildren(...items);
        inspectBtn.hidden = false;
        inspectBtn.addEventListener('click', () => {
          const open = drawer.hidden;
          morph(() => {
            drawer.hidden = !open;
            inspectBtn.textContent = open ? 'Hide' : 'Inspect';
            inspectBtn.setAttribute('aria-expanded', String(open));
          });
        });
      }
    } catch {
      if (file === chosen && summary.isConnected) summary.textContent = '';
    }
  }

  // ── Crop ───────────────────────────────────────────────

  function toggleCrop(on) {
    const image = $('#crop-image', options);
    cropper?.destroy();
    cropper = null;
    $('#aspects', options).hidden = !on;
    $('#crop-readout', options).textContent = '';
    if (!on) return;

    const aspect = $('input[name="aspect"]:checked', options).value;
    cropper = new Cropper(image, {
      viewMode: 1,
      autoCropArea: 0.86,
      aspectRatio: aspect ? Number(aspect) : NaN,
      background: false,
      guides: true,
      zoomable: false,
      rotatable: false,
      scalable: false,
      movable: false,
      toggleDragModeOnDblclick: false,
      // Browsers already apply EXIF rotation, and so does ffmpeg; the crop
      // box is in those displayed coordinates.
      checkOrientation: false,
      crop: (event) => writeCrop(image, event.detail),
    });
  }

  function writeCrop(image, box) {
    const x = Math.max(0, Math.round(box.x));
    const y = Math.max(0, Math.round(box.y));
    const w = Math.max(1, Math.min(Math.round(box.width), image.naturalWidth - x));
    const h = Math.max(1, Math.min(Math.round(box.height), image.naturalHeight - y));
    $('#crop-x', options).value = x;
    $('#crop-y', options).value = y;
    $('#crop-w', options).value = w;
    $('#crop-h', options).value = h;
    $('#crop-readout', options).textContent = `${w} × ${h}`;
  }

  // ── Player and trimmer ─────────────────────────────────

  // The player and the trimmer are one thing: a timeline with a playhead and
  // two handles, and playback that stays inside the part being kept. A
  // duration of 0 means the browser can't read the file, and only the typed
  // times are left.
  function createTrimmer({ media = null, duration, strip = 'ruler' }) {
    const root = $('#trimmer', options);
    const lane = $('#lane', root);
    const canvas = $('#strip', root);
    const handles = { start: $('#handle-start', root), end: $('#handle-end', root) };
    const texts = { start: $('#trim-start-text', root), end: $('#trim-end-text', root) };
    const fields = { start: $('#trim-start', root), end: $('#trim-end', root) };
    const lengthOut = $('#trim-length', root);
    const resetButton = $('#trim-reset', root);
    const clock = $('#clock-now', root);
    const panel = $('.options', options);

    const life = new AbortController();
    const on = (target, type, fn) => target.addEventListener(type, fn, { signal: life.signal });
    const token = { cancelled: false };
    let observer = null;
    let frame = 0;
    const destroy = () => {
      token.cancelled = true;
      life.abort();
      observer?.disconnect();
      cancelAnimationFrame(frame);
      media?.pause();
    };

    // Enter in a time box must not submit the whole form.
    for (const edge of ['start', 'end']) {
      on(texts[edge], 'keydown', (event) => {
        if (event.key !== 'Enter') return;
        event.preventDefault();
        texts[edge].blur();
      });
    }

    if (!(duration > 0)) {
      root.dataset.state = 'unavailable';
      for (const edge of ['start', 'end']) {
        on(texts[edge], 'input', () => { fields[edge].value = texts[edge].value.trim(); });
      }
      return { destroy };
    }

    const gap = Math.min(duration, clamp(duration / 100, 0.1, 1));
    let start = 0;
    let end = duration;

    function render() {
      root.style.setProperty('--a', start / duration);
      root.style.setProperty('--b', end / duration);
      const trimmed = start > 0 || end < duration;
      for (const [edge, value] of [['start', start], ['end', end]]) {
        const label = formatTime(value);
        handles[edge].dataset.time = label;
        handles[edge].setAttribute('aria-valuemin', '0');
        handles[edge].setAttribute('aria-valuemax', duration.toFixed(1));
        handles[edge].setAttribute('aria-valuenow', value.toFixed(1));
        handles[edge].setAttribute('aria-valuetext', label);
        if (document.activeElement !== texts[edge]) texts[edge].value = label;
      }
      fields.start.value = start > 0 ? formatTime(start) : '';
      fields.end.value = end < duration ? formatTime(end) : '';
      root.classList.toggle('is-trimmed', trimmed);
      resetButton.hidden = !trimmed;
      lengthOut.textContent = trimmed
        ? `Keeping ${formatTime(end - start)} of ${formatTime(duration)}`
        : `Full length · ${formatTime(duration)}`;
    }

    function setEdge(edge, time) {
      const snapped = Math.round(time * 10) / 10;
      if (edge === 'start') {
        start = clamp(snapped, 0, end - gap);
      } else {
        end = clamp(snapped, start + gap, duration);
        if (duration - end < 0.05) end = duration;
      }
      render();
      seek(edge === 'start' ? start : end);
    }

    // Seeks are queued one at a time, so dragging stays smooth on big files.
    let wanted = null;
    function seek(time) {
      wanted = clamp(time, 0, duration);
      if (!media.seeking) applySeek();
    }
    function applySeek() {
      media.currentTime = wanted;
      wanted = null;
      showPlayhead();
    }
    function showPlayhead() {
      root.style.setProperty('--p', clamp(media.currentTime / duration, 0, 1));
      clock.textContent = formatTime(media.currentTime, { tenths: true });
    }

    const timeAt = (clientX) => {
      const box = lane.getBoundingClientRect();
      return clamp((clientX - box.left) / box.width, 0, 1) * duration;
    };

    for (const edge of ['start', 'end']) {
      const handle = handles[edge];
      let offset = 0;
      on(handle, 'pointerdown', (event) => {
        event.preventDefault();
        handle.setPointerCapture(event.pointerId);
        handle.classList.add('is-dragging');
        handle.focus({ preventScroll: true });
        offset = timeAt(event.clientX) - (edge === 'start' ? start : end);
      });
      on(handle, 'pointermove', (event) => {
        if (handle.hasPointerCapture(event.pointerId)) setEdge(edge, timeAt(event.clientX) - offset);
      });
      const release = () => handle.classList.remove('is-dragging');
      on(handle, 'pointerup', release);
      on(handle, 'pointercancel', release);
      on(handle, 'keydown', (event) => {
        const step = event.shiftKey ? 1 : 0.1;
        const value = edge === 'start' ? start : end;
        const next = { ArrowLeft: value - step, ArrowDown: value - step, ArrowRight: value + step, ArrowUp: value + step, Home: 0, End: duration }[event.key];
        if (next === undefined) return;
        event.preventDefault();
        setEdge(edge, next);
      });
      on(texts[edge], 'change', () => {
        const typed = parseTime(texts[edge].value);
        if (typed !== null) setEdge(edge, typed);
        render();
      });
    }

    // Anywhere else on the timeline scrubs the player.
    const scrubber = $('#scrubber', root);
    const showHover = (event) => {
      if (!scrubber || event.pointerType !== 'mouse') return;
      if (event.target.closest('.handle')) {
        scrubber.classList.remove('is-shown');
        return;
      }
      const box = lane.getBoundingClientRect();
      const frac = clamp((event.clientX - box.left) / box.width, 0, 1);
      root.style.setProperty('--h', frac);
      scrubber.dataset.time = formatTime(frac * duration);
      scrubber.classList.add('is-shown');
    };
    on(lane, 'pointerdown', (event) => {
      if (event.target.closest('.handle')) return;
      event.preventDefault();
      lane.setPointerCapture(event.pointerId);
      seek(timeAt(event.clientX));
      showHover(event);
    });
    on(lane, 'pointermove', (event) => {
      if (lane.hasPointerCapture(event.pointerId)) seek(timeAt(event.clientX));
      showHover(event);
    });
    on(lane, 'pointerleave', () => scrubber?.classList.remove('is-shown'));

    on(resetButton, 'click', () => {
      start = 0;
      end = duration;
      render();
      seek(0);
    });

    const stopped = () => media.paused || media.ended;
    const toggle = () => {
      if (!stopped()) return media.pause();
      if (media.ended || media.currentTime < start - 0.05 || media.currentTime >= end - 0.05) media.currentTime = start;
      media.play().catch(() => {});
    };
    const follow = () => {
      showPlayhead();
      if (stopped()) return;
      if (end < duration && media.currentTime >= end) {
        media.pause();
        media.currentTime = start;
        return;
      }
      frame = requestAnimationFrame(follow);
    };
    const reflect = () => {
      panel.classList.toggle('is-playing', !stopped());
      $('#play', root).setAttribute('aria-label', stopped() ? 'Play' : 'Pause');
    };
    on(media, 'play', () => { reflect(); follow(); });
    on(media, 'pause', reflect);
    on(media, 'ended', reflect);
    on(media, 'timeupdate', showPlayhead);
    on(media, 'seeked', () => {
      if (wanted !== null) applySeek();
      showPlayhead();
    });

    on($('#play', root), 'click', toggle);
    const viewer = $('#viewer', options);
    if (viewer) on(viewer, 'click', toggle);
    const mute = $('#mute', root);
    on(mute, 'click', () => {
      media.muted = !media.muted;
      mute.classList.toggle('is-muted', media.muted);
      mute.setAttribute('aria-pressed', String(media.muted));
    });
    on(document, 'keydown', (event) => {
      if (event.metaKey || event.ctrlKey || event.altKey) return;
      if (event.target.closest('input, button, a, textarea, select')) return;
      if (event.code === 'Space') {
        event.preventDefault();
        toggle();
      } else if (event.code === 'ArrowLeft' || event.code === 'ArrowRight') {
        event.preventDefault();
        const delta = (event.shiftKey ? 1 : 0.1) * (event.code === 'ArrowRight' ? 1 : -1);
        seek(media.currentTime + delta);
      } else if (event.code === 'KeyI') {
        event.preventDefault();
        setEdge('start', media.currentTime);
      } else if (event.code === 'KeyO') {
        event.preventDefault();
        setEdge('end', media.currentTime);
      }
    });
    $('#clock-total', root).textContent = ` / ${formatTime(duration)}`;
    showPlayhead();

    // The picture behind the handles: frames of a video, the waveform of a
    // recording, or a plain ruler.
    async function paint() {
      const width = lane.clientWidth;
      const height = lane.clientHeight;
      if (!width || !height) return;
      const ratio = window.devicePixelRatio || 1;
      canvas.width = Math.round(width * ratio);
      canvas.height = Math.round(height * ratio);
      const ctx = canvas.getContext('2d');
      ctx.scale(ratio, ratio);
      try {
        if (strip === 'film') await paintFilm(ctx, width, height, duration, token);
        else if (strip === 'wave' && await paintWave(ctx, width, height, duration, token)) return;
        else if (strip !== 'film') paintRuler(ctx, width, height, duration);
      } catch {
        if (!token.cancelled) paintRuler(ctx, width, height, duration);
      }
    }

    render();
    root.dataset.state = 'ready';
    let painted = 0;
    const repaint = debounce(() => {
      if (token.cancelled || lane.clientWidth === painted) return;
      painted = lane.clientWidth;
      paint();
    }, 200);
    painted = lane.clientWidth;
    document.fonts.ready.then(() => { if (!token.cancelled) paint(); });
    observer = new ResizeObserver(repaint);
    observer.observe(lane);

    return { destroy };
  }

  // Frames from across the video, side by side.
  async function paintFilm(ctx, width, height, duration, token) {
    const probe = document.createElement('video');
    probe.muted = true;
    probe.playsInline = true;
    probe.preload = 'auto';
    probe.src = objectUrl();
    try {
      await once(probe, 'loadeddata');
      const aspect = probe.videoWidth / probe.videoHeight || 16 / 9;
      const count = clamp(Math.round(width / (height * aspect)), 4, 24);
      const tile = width / count;
      for (let i = 0; i < count && !token.cancelled; i++) {
        probe.currentTime = Math.min(((i + 0.5) / count) * duration, Math.max(0, duration - 0.05));
        await once(probe, 'seeked');
        if (token.cancelled) break;
        // Fill the tile, cropping whatever doesn't fit.
        const scale = Math.max(tile / probe.videoWidth, height / probe.videoHeight);
        const sw = tile / scale;
        const sh = height / scale;
        ctx.drawImage(probe, (probe.videoWidth - sw) / 2, (probe.videoHeight - sh) / 2, sw, sh, i * tile, 0, Math.ceil(tile), height);
        if (i > 0) {
          ctx.fillStyle = 'rgba(0, 0, 0, 0.5)';
          ctx.fillRect(Math.round(i * tile), 0, 1, height);
        }
        if (i === Math.min(1, count - 1)) thumbFrom(probe);
      }
    } finally {
      probe.removeAttribute('src');
      probe.load();
    }
  }

  function thumbFrom(video) {
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 80;
    const side = Math.min(video.videoWidth, video.videoHeight);
    canvas.getContext('2d').drawImage(video, (video.videoWidth - side) / 2, (video.videoHeight - side) / 2, side, side, 0, 0, 80, 80);
    setThumb(canvas);
  }

  // The loudness of a recording over time. Decoding needs the whole file in
  // memory, so long or large ones get the ruler instead.
  async function paintWave(ctx, width, height, duration, token) {
    if (!file || file.size > 150 * 2 ** 20 || duration > 30 * 60) return false;
    const decoder = new OfflineAudioContext(1, 1, 8000);
    const audio = await decoder.decodeAudioData(await file.arrayBuffer());
    if (token.cancelled) return true;

    const bars = Math.floor(width / 3);
    const per = audio.length / bars;
    const stride = Math.max(1, Math.floor(per / 400));
    const peaks = new Float32Array(bars);
    let loudest = 0;
    for (let channel = 0; channel < audio.numberOfChannels; channel++) {
      const samples = audio.getChannelData(channel);
      for (let i = 0; i < bars; i++) {
        let peak = peaks[i];
        for (let j = Math.floor(i * per), to = Math.floor((i + 1) * per); j < to; j += stride) {
          const value = Math.abs(samples[j]);
          if (value > peak) peak = value;
        }
        peaks[i] = peak;
        if (peak > loudest) loudest = peak;
      }
    }

    ctx.clearRect(0, 0, width, height);
    ctx.fillStyle = 'rgba(255, 255, 255, 0.08)';
    ctx.fillRect(0, Math.round(height / 2), width, 1);
    ctx.fillStyle = '#d4d3ce';
    for (let i = 0; i < bars; i++) {
      const bar = Math.max(2, (peaks[i] / (loudest || 1)) * (height - 14));
      ctx.fillRect(i * 3, (height - bar) / 2, 2, bar);
    }
    return true;
  }

  function paintRuler(ctx, width, height, duration) {
    const steps = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200];
    const step = steps.find((s) => (s / duration) * width >= 72) ?? steps.at(-1);
    const minor = step / 5;
    ctx.clearRect(0, 0, width, height);
    ctx.font = '10px "Geist Mono", ui-monospace, monospace';
    ctx.textBaseline = 'top';
    for (let i = 0; i * minor <= duration; i++) {
      const x = Math.round(((i * minor) / duration) * width) + 0.5;
      const major = i % 5 === 0;
      ctx.fillStyle = major ? '#4a4a4a' : '#2a2a2a';
      ctx.fillRect(x, major ? height - 14 : height - 7, 1, major ? 14 : 7);
      if (major && x < width - 34) {
        ctx.fillStyle = '#7d7d7d';
        ctx.fillText(formatTime(i * minor), x + 5, 8);
      }
    }
  }

  // ── Submitting ─────────────────────────────────────────

  function setBusy(label) {
    const button = $('#submit', options);
    form.toggleAttribute('aria-busy', label !== null);
    if (!button) return;
    const text = button.firstElementChild;
    if (label === null) {
      button.disabled = false;
      text.textContent = button.dataset.label ?? text.textContent;
      return;
    }
    button.dataset.label ??= text.textContent;
    button.disabled = true;
    text.textContent = label;
  }

  function setUpload(fraction) {
    uploaded = fraction;
    syncHero();
    uploadBar.hidden = fraction === null;
    uploadBar.style.setProperty('--p', `${(fraction ?? 0) * 100}%`);
  }

  function errorMessage(xhr) {
    if (!xhr || xhr.status === 0) return "Can't reach the server. Is it still running?";
    const type = xhr.getResponseHeader('Content-Type') ?? '';
    const text = (xhr.responseText ?? '').trim();
    if (type.startsWith('text/plain') && text && text.length < 300) return text;
    return `Something went wrong (HTTP ${xhr.status}).`;
  }

  form.addEventListener('htmx:beforeRequest', (event) => {
    if (event.target !== form) return;
    clearError();
    $('#media', options)?.pause();
    uploading = file !== null;
    if (uploading) setUpload(0);
    setBusy(uploading ? 'Uploading…' : 'Starting…');
  });

  // Fires for the upload first, then for the (tiny) response.
  form.addEventListener('htmx:xhr:progress', (event) => {
    if (event.target !== form || !uploading || !event.detail.lengthComputable) return;
    const fraction = event.detail.loaded / event.detail.total;
    setUpload(fraction);
    if (fraction >= 1) {
      uploading = false;
      setBusy('Starting…');
    } else {
      setBusy(`Uploading ${Math.floor(fraction * 100)}%`);
    }
  });

  form.addEventListener('htmx:afterRequest', (event) => {
    if (event.target !== form) return;
    setBusy(null);
    setUpload(null);
    if (event.detail.successful) reset();
    else showError(errorMessage(event.detail.xhr));
  });

  // ── Queue ──────────────────────────────────────────────

  const jobs = $('#jobs');
  const clearFinished = $('#clear-finished');

  // A job the server no longer knows (expired, or the server restarted)
  // answers 404: drop its card instead of polling forever.
  document.body.addEventListener('htmx:beforeSwap', (event) => {
    const { xhr, target } = event.detail;
    if (xhr.status === 404 && target.classList.contains('job')) {
      event.detail.shouldSwap = false;
      event.detail.isError = false;
      target.remove();
    }
  });

  const seen = new Map(); // job id -> last state, to notice the moment one finishes
  function syncQueue(announce = true) {
    const active = jobs.querySelectorAll('.job[data-state="queued"], .job[data-state="running"]').length;
    document.title = active ? `(${active}) Prism` : 'Prism';
    clearFinished.hidden = !jobs.querySelector('.job[data-state="done"], .job[data-state="failed"]');

    const present = new Set();
    for (const job of jobs.querySelectorAll('.job')) {
      const state = job.dataset.state;
      present.add(job.id);
      if (announce && seen.get(job.id) !== state) {
        if (state === 'done') hero.celebrate();
        else if (state === 'failed') hero.stumble();
        // A new job usually starts at once; ask again soon rather than
        // showing it as queued until the next regular check.
        else if (state === 'queued' && !seen.has(job.id)) setTimeout(() => job.isConnected && window.htmx?.trigger(job, 'refresh'), 280);
      }
      seen.set(job.id, state);
    }
    for (const id of seen.keys()) if (!present.has(id)) seen.delete(id);
    syncHero();
  }
  new MutationObserver(() => syncQueue()).observe(jobs, {
    childList: true, subtree: true, attributes: true, attributeFilter: ['data-state', 'data-progress'],
  });
  syncQueue(false);

  clearFinished.addEventListener('click', () => {
    for (const job of jobs.querySelectorAll('.job[data-state="done"], .job[data-state="failed"]')) {
      $('.icon-btn', job).click();
    }
  });

  // ── Click-to-copy converted images ─────────────────────

  const canCopyImage = Boolean(navigator.clipboard?.write && typeof ClipboardItem !== 'undefined');
  if (!canCopyImage) document.documentElement.classList.add('no-clipboard');

  async function fetchAsPng(url) {
    const response = await fetch(url);
    if (!response.ok) throw new Error('download failed');
    const blob = await response.blob();
    if (blob.type === 'image/png') return blob;
    const canvas = document.createElement('canvas');
    if (typeof createImageBitmap === 'function') {
      const bmp = await createImageBitmap(blob);
      try {
        canvas.width = bmp.width;
        canvas.height = bmp.height;
        canvas.getContext('2d').drawImage(bmp, 0, 0);
      } finally {
        bmp.close();
      }
    } else {
      const objUrl = URL.createObjectURL(blob);
      try {
        const img = new Image();
        img.src = objUrl;
        await once(img, 'load');
        canvas.width = img.naturalWidth;
        canvas.height = img.naturalHeight;
        canvas.getContext('2d').drawImage(img, 0, 0);
      } finally {
        URL.revokeObjectURL(objUrl);
      }
    }
    return new Promise((resolve, reject) => {
      canvas.toBlob((out) => (out ? resolve(out) : reject(new Error('png encode failed'))), 'image/png');
    });
  }

  jobs.addEventListener('click', (event) => {
    const button = event.target.closest('.copy-image');
    if (!button || !canCopyImage || button.disabled) return;
    const url = button.dataset.copyUrl;
    const label = $('span', button);
    if (!url || !label) return;

    // Pass the Promise directly into ClipboardItem so browser gesture activation is preserved.
    button.disabled = true;
    const item = new ClipboardItem({ 'image/png': fetchAsPng(url) });
    navigator.clipboard.write([item]).then(() => {
      button.classList.add('is-copied');
      label.textContent = 'Copied';
      setTimeout(() => {
        button.classList.remove('is-copied');
        label.textContent = 'Copy';
        button.disabled = false;
      }, 1600);
    }, () => {
      label.textContent = 'Failed';
      setTimeout(() => {
        label.textContent = 'Copy';
        button.disabled = false;
      }, 1600);
    });
  });

  // ── Keyboard shortcuts (Esc to reset, ⌘/Ctrl+Enter to submit) ─

  document.addEventListener('keydown', (event) => {
    if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
      const submit = $('#submit', options);
      if (submit && !submit.disabled && !form.hasAttribute('aria-busy')) {
        event.preventDefault();
        form.requestSubmit();
      }
      return;
    }
    if (event.key === 'Escape') {
      if (event.target instanceof HTMLInputElement && event.target.closest('.time-field')) {
        event.target.blur();
        return;
      }
      if (form.dataset.mode !== 'idle' && !form.hasAttribute('aria-busy')) {
        event.preventDefault();
        reset();
      }
    }
  });

  // ── Drag, drop and paste, anywhere on the page ─────────

  const looksLikeLink = (text) => /^https?:\/\/\S+$/i.test(text);
  const carries = (event, type) => Array.from(event.dataTransfer?.types ?? []).includes(type);
  const droppable = (event) => carries(event, 'Files') || carries(event, 'text/uri-list');
  let dragDepth = 0;

  function endDrag() {
    dragDepth = 0;
    dragging = false;
    document.body.classList.remove('is-dragging');
    syncHero();
  }

  window.addEventListener('dragenter', (event) => {
    if (!droppable(event)) return;
    event.preventDefault();
    dragDepth++;
    dragging = true;
    document.body.classList.add('is-dragging');
    syncHero();
  });
  window.addEventListener('dragover', (event) => {
    if (!droppable(event)) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = 'copy';
  });
  window.addEventListener('dragleave', (event) => {
    if (droppable(event) && --dragDepth <= 0) endDrag();
  });
  window.addEventListener('drop', (event) => {
    if (!droppable(event)) return;
    event.preventDefault();
    endDrag();
    const dropped = event.dataTransfer.files[0];
    const link = event.dataTransfer.getData('text/uri-list').split('\n')[0].trim();
    if (dropped) setFile(dropped);
    else if (looksLikeLink(link) && !urlInput.disabled) setLink(link);
  });

  document.addEventListener('paste', (event) => {
    const data = event.clipboardData;
    if (!data) return;
    if (data.files.length > 0) {
      event.preventDefault();
      setFile(data.files[0]);
      return;
    }
    // Typing fields handle their own paste.
    if (event.target instanceof HTMLInputElement || urlInput.disabled) return;
    const text = data.getData('text/plain').trim();
    if (looksLikeLink(text)) {
      event.preventDefault();
      setLink(text);
    }
  });
})();
