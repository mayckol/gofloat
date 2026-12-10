// gofloat demo map. The htmx fragments carry the data (data-vessels, data-facilities, data-route); this
// script only draws it: ports, ships that glide to a new position, their wake, and a cargo's route.
(() => {
  'use strict';

  const still = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  const GLIDE_MS = 1500;
  const WAKE_POINTS = 8;

  const map = L.map('map', { worldCopyJump: true, zoomControl: true }).setView([42, -25], 3);
  // OpenStreetMap's standard tiles: free, no key, attribution required (tile usage policy).
  L.tileLayer('https://tile.openstreetmap.org/{z}/{x}/{y}.png', {
    maxZoom: 19,
    attribution: '&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a> contributors',
  }).addTo(map);

  const portLayer = L.layerGroup().addTo(map);
  const wakeLayer = L.layerGroup().addTo(map);
  const routeLayer = L.layerGroup().addTo(map);
  const shipLayer = L.layerGroup().addTo(map);
  const pickLayer = L.layerGroup().addTo(map);

  let facilities = {}; // code -> [lat, lng], only those the role may see
  let lastVessels = [];
  const ships = new Map(); // id -> { marker, pos, heading, trail }
  let selectedVessel = null;
  let jumpNext = true; // after a role switch ships jump: a new view is not a move
  let replay = null;

  const SHIP_SVG = '<svg viewBox="0 0 34 34" width="34" height="34" aria-hidden="true">' +
    '<path class="body" d="M17 2C22 7 25 11 25 16V29Q25 32 22 32H12Q9 32 9 29V16C9 11 12 7 17 2Z" fill="#0b2545" stroke="#fff" stroke-width="1.5"/>' +
    '<rect x="13" y="19" width="8" height="7" rx="1.5" fill="#5ed1c8"/></svg>';

  function shipIcon(extra) {
    return L.divIcon({
      className: 'ship-marker' + (extra ? ' ' + extra : ''),
      html: '<div class="hull"><div class="bob">' + SHIP_SVG + '</div></div>',
      iconSize: [34, 34],
      iconAnchor: [17, 17],
    });
  }

  function readJSON(id, key) {
    const el = document.getElementById(id);
    if (!el) return null;
    try { return JSON.parse(el.dataset[key]); } catch { return null; }
  }

  // Bearing in degrees from a to b, 0 = north.
  function bearing(a, b) {
    const rad = Math.PI / 180;
    const y = Math.sin((b[1] - a[1]) * rad) * Math.cos(b[0] * rad);
    const x = Math.cos(a[0] * rad) * Math.sin(b[0] * rad) - Math.sin(a[0] * rad) * Math.cos(b[0] * rad) * Math.cos((b[1] - a[1]) * rad);
    return (Math.atan2(y, x) / rad + 360) % 360;
  }

  const ease = (t) => (t < 0.5 ? 4 * t * t * t : 1 - Math.pow(-2 * t + 2, 3) / 2);

  function setHeading(marker, deg) {
    const hull = marker.getElement() && marker.getElement().querySelector('.hull');
    if (hull) hull.style.setProperty('--heading', deg + 'deg');
  }

  // glide moves a marker from a to b over ms, then calls done.
  function glide(marker, a, b, ms, done) {
    if (still) { marker.setLatLng(b); if (done) done(); return; }
    const start = performance.now();
    function frame(now) {
      const t = Math.min(1, (now - start) / ms);
      const k = ease(t);
      marker.setLatLng([a[0] + (b[0] - a[0]) * k, a[1] + (b[1] - a[1]) * k]);
      if (t < 1) requestAnimationFrame(frame); else if (done) done();
    }
    requestAnimationFrame(frame);
  }

  function drawWake(ship) {
    ship.wake.forEach((line) => wakeLayer.removeLayer(line));
    ship.wake = [];
    const pts = ship.trail.concat([ship.pos]);
    for (let i = 1; i < pts.length; i++) {
      const line = L.polyline([pts[i - 1], pts[i]], {
        color: '#0e8a83', weight: 3, opacity: 0.12 + 0.5 * (i / pts.length), lineCap: 'round', interactive: false,
      }).addTo(wakeLayer);
      ship.wake.push(line);
    }
  }

  // A vessel's spot: its coordinates when the role sees them, otherwise its facility, otherwise none.
  function spotOf(v) {
    if (v.lat != null && v.lng != null) return { pos: [v.lat, v.lng], atPort: false };
    if (v.facility && facilities[v.facility]) return { pos: facilities[v.facility], atPort: true };
    return null;
  }

  function syncVessels() {
    const seen = new Set();
    for (const v of lastVessels) {
      const spot = spotOf(v);
      if (!spot) continue;
      seen.add(v.id);
      let ship = ships.get(v.id);
      if (!ship) {
        const marker = L.marker(spot.pos, { icon: shipIcon(spot.atPort ? 'at-port' : ''), keyboard: true, title: v.name })
          .bindTooltip(v.name + (spot.atPort ? ' (at ' + v.facility + ')' : ''), { direction: 'top', offset: [0, -14] })
          .on('click', () => htmx.ajax('GET', '/demo/vessels/' + v.id, { target: '#detail' }))
          .addTo(shipLayer);
        ship = { marker, pos: spot.pos, heading: 90, trail: [], wake: [] };
        ships.set(v.id, ship);
        continue;
      }
      ship.marker.setTooltipContent(v.name + (spot.atPort ? ' (at ' + v.facility + ')' : ''));
      if (ship.marker.getElement()) ship.marker.getElement().classList.toggle('at-port', spot.atPort);
      const moved = ship.pos[0] !== spot.pos[0] || ship.pos[1] !== spot.pos[1];
      if (!moved) continue;
      if (jumpNext) {
        ship.pos = spot.pos;
        ship.trail = [];
        ship.marker.setLatLng(spot.pos);
        drawWake(ship);
        continue;
      }
      const from = ship.pos;
      ship.heading = bearing(from, spot.pos);
      setHeading(ship.marker, ship.heading);
      ship.trail = ship.trail.concat([from]).slice(-WAKE_POINTS);
      ship.pos = spot.pos;
      glide(ship.marker, from, spot.pos, GLIDE_MS, () => drawWake(ship));
    }
    for (const [id, ship] of ships) {
      if (seen.has(id)) continue;
      shipLayer.removeLayer(ship.marker);
      ship.wake.forEach((line) => wakeLayer.removeLayer(line));
      ships.delete(id);
    }
    jumpNext = false;
    markSelected();
  }

  function markSelected() {
    for (const [id, ship] of ships) {
      const el = ship.marker.getElement();
      if (el) el.classList.toggle('selected', id === selectedVessel);
      setHeading(ship.marker, ship.heading);
    }
  }

  function syncFacilities() {
    const list = readJSON('facility-data', 'facilities');
    if (!list) return;
    portLayer.clearLayers();
    facilities = {};
    for (const f of list) {
      facilities[f.code] = [f.lat, f.lng];
      const cls = 'port-marker' + (f.private ? ' private' : '') + (f.active ? '' : ' inactive');
      L.marker([f.lat, f.lng], { icon: L.divIcon({ className: '', html: '<div class="' + cls + '"></div>', iconSize: [12, 12] }), title: f.code })
        .bindTooltip(f.code + ' · ' + f.name + (f.private ? ' (private)' : ''), { direction: 'top' })
        .on('click', () => htmx.ajax('GET', '/demo/facilities/' + encodeURIComponent(f.code), { target: '#detail' }))
        .addTo(portLayer);
    }
    syncVessels(); // ships placed at a facility need its coordinates
  }

  function stopReplay() {
    if (replay) { replay.stopped = true; routeLayer.removeLayer(replay.marker); replay = null; }
  }

  // replayVoyage sails a ghost ship once along path, about 4 s in all.
  function replayVoyage(path) {
    stopReplay();
    if (still || path.length < 2) return;
    const marker = L.marker(path[0], { icon: shipIcon('ghost'), interactive: false }).addTo(routeLayer);
    const run = { marker, stopped: false };
    replay = run;
    const legMs = Math.max(400, 4000 / (path.length - 1));
    let i = 0;
    function next() {
      if (run.stopped) return;
      if (i >= path.length - 1) { setTimeout(() => { if (replay === run) stopReplay(); }, 800); return; }
      setHeading(marker, bearing(path[i], path[i + 1]));
      glide(marker, path[i], path[i + 1], legMs, () => { i++; next(); });
    }
    setTimeout(next, 300);
  }

  function syncRoute() {
    stopReplay();
    routeLayer.clearLayers();
    const route = readJSON('route-data', 'route');
    selectedVessel = route ? route.vessel_id : null;
    markSelected();
    if (!route) return;

    const travelled = [route.origin];
    for (const p of route.points || []) {
      const pos = p.lat != null ? [p.lat, p.lng] : facilities[p.facility];
      if (!pos) continue;
      const last = travelled[travelled.length - 1];
      if (last[0] !== pos[0] || last[1] !== pos[1]) travelled.push(pos);
    }
    const end = travelled[travelled.length - 1];
    L.polyline(travelled, { color: '#d9534f', weight: 3, dashArray: '8 8', opacity: 0.9 }).addTo(routeLayer);
    if (route.status === 'pending' || route.status === 'in_transit') {
      L.polyline([end, route.destination], { color: '#d9534f', weight: 2, dashArray: '2 8', opacity: 0.6 }).addTo(routeLayer);
    }
    L.circleMarker(route.origin, { radius: 7, color: '#0e8a83', weight: 3, fillColor: '#fff', fillOpacity: 1 })
      .bindTooltip('Origin').addTo(routeLayer);
    L.circleMarker(route.destination, { radius: 7, color: '#d9534f', weight: 3, fillColor: '#fff', fillOpacity: 1 })
      .bindTooltip('Destination').addTo(routeLayer);
    map.flyToBounds(L.latLngBounds(travelled.concat([route.destination])).pad(0.35), { duration: still ? 0 : 0.8, maxZoom: 7 });
    const ship = ships.get(route.vessel_id);
    if (ship && travelled.length >= 2) {
      ship.heading = bearing(travelled[travelled.length - 2], end);
      setHeading(ship.marker, ship.heading);
    }
    if (route.status === 'in_transit' || route.status === 'delivered') replayVoyage(travelled);
  }

  // Map clicks fill the coordinates of the location fieldset last used in the open form.
  let pickTarget = null;
  document.addEventListener('focusin', (e) => {
    const fs = e.target.closest && e.target.closest('[data-pick]');
    if (fs) pickTarget = fs;
  });
  function pickFieldset() {
    if (pickTarget && document.body.contains(pickTarget)) return pickTarget;
    return document.querySelector('#detail [data-pick]');
  }
  map.on('click', (e) => {
    const fs = pickFieldset();
    if (!fs) return;
    const { lat } = e.latlng;
    const lng = e.latlng.wrap().lng;
    fs.querySelector('[data-pick-lat]').value = lat.toFixed(6);
    fs.querySelector('[data-pick-lng]').value = lng.toFixed(6);
    fs.classList.add('picking');
    pickLayer.clearLayers();
    L.marker([lat, lng], { icon: L.divIcon({ className: '', html: '<div class="pick-pin"></div>', iconSize: [14, 14] }), interactive: false }).addTo(pickLayer);
  });

  document.body.addEventListener('role-changed', () => { jumpNext = true; });
  document.body.addEventListener('htmx:afterSettle', (e) => {
    switch (e.detail.target.id) {
      case 'vessels':
        lastVessels = readJSON('vessel-data', 'vessels') || [];
        syncVessels();
        break;
      case 'facilities':
        syncFacilities();
        break;
      case 'detail':
        pickLayer.clearLayers();
        pickTarget = null;
        document.getElementById('map-hint').hidden = !document.querySelector('#detail [data-pick]');
        syncRoute();
        break;
    }
  });
})();
