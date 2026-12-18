(() => {
  const iw = window.innerWidth || document.documentElement.clientWidth || 0;
  const ih = window.innerHeight || document.documentElement.clientHeight || 0;

  if (!window.__jevNodes) {
    window.__jevNodes = new WeakMap();
    window.__jevNextNodeId = 1;
  }

  function getNodeId(el) {
    let id = window.__jevNodes.get(el);
    if (!id) {
      id = window.__jevNextNodeId++;
      window.__jevNodes.set(el, id);
    }
    return id;
  }

  const interactiveRoles = new Set([
    'button', 'link', 'textbox', 'combobox', 'checkbox', 'radio',
    'tab', 'menuitem', 'option', 'searchbox', 'switch', 'slider'
  ]);
  const selector = [
    'a[href]', 'button', 'input', 'textarea', 'select', 'summary',
    '[role]', '[contenteditable="true"]', '[contenteditable=""]', '[tabindex]'
  ].join(',');

  function collectRoots(root, out) {
    out.push(root);
    const all = root.querySelectorAll('*');
    for (let i = 0; i < all.length; i++) {
      if (all[i].shadowRoot) {
        collectRoots(all[i].shadowRoot, out);
      }
    }
  }

  function isInteractive(el) {
    const tag = el.tagName.toLowerCase();
    if (tag === 'input' && (el.type || '').toLowerCase() === 'hidden') return false;
    if (el.disabled || el.getAttribute('aria-disabled') === 'true') return false;
    if (tag === 'a' && el.hasAttribute('href')) return true;
    if (tag === 'button' || tag === 'input' || tag === 'textarea' || tag === 'select' || tag === 'summary') return true;
    const role = (el.getAttribute('role') || '').toLowerCase();
    if (interactiveRoles.has(role)) return true;
    if (el.isContentEditable) return true;
    const ti = el.getAttribute('tabindex');
    if (ti !== null && ti !== '' && Number(ti) >= 0) return true;
    return false;
  }

  function isVisible(el) {
    const style = window.getComputedStyle(el);
    if (!style) return false;
    if (style.display === 'none' || style.visibility === 'hidden') return false;
    if (parseFloat(style.opacity || '1') <= 0.01) return false;
    if (style.pointerEvents === 'none') return false;
    const rect = el.getBoundingClientRect();
    if (rect.width < 4 || rect.height < 4) return false;
    if (rect.bottom <= 0 || rect.right <= 0 || rect.top >= ih || rect.left >= iw) return false;
    return true;
  }

  function deepElementFromPoint(x, y) {
    let cur = document.elementFromPoint(x, y);
    while (cur && cur.shadowRoot) {
      const inner = cur.shadowRoot.elementFromPoint(x, y);
      if (!inner || inner === cur) break;
      cur = inner;
    }
    return cur;
  }

  function isOccluded(el, cx, cy) {
    if (cx < 0 || cy < 0 || cx >= iw || cy >= ih) return true;
    const hit = deepElementFromPoint(cx, cy);
    if (!hit) return true;
    if (hit === el || el.contains(hit) || hit.contains(el)) return false;
    if (el.id) {
      const lbl = hit.closest('label');
      if (lbl && lbl.htmlFor === el.id) return false;
    }
    return true;
  }

  function getLabel(el) {
    const aria = (el.getAttribute('aria-label') || '').trim();
    if (aria) return aria;
    const labelledBy = el.getAttribute('aria-labelledby');
    if (labelledBy) {
      const parts = labelledBy.split(/\s+/).map(id => {
        const ref = document.getElementById(id);
        return ref ? (ref.innerText || ref.textContent || '').trim() : '';
      }).filter(Boolean);
      if (parts.length) return parts.join(' ');
    }
    if (el.id) {
      try {
        const lbl = document.querySelector('label[for="' + CSS.escape(el.id) + '"]');
        if (lbl) {
          const t = (lbl.innerText || lbl.textContent || '').trim();
          if (t) return t;
        }
      } catch (_) {}
    }
    const parentLabel = el.closest('label');
    if (parentLabel) {
      const t = (parentLabel.innerText || parentLabel.textContent || '').trim();
      if (t) return t;
    }
    const txt = (el.innerText || el.textContent || '').replace(/\s+/g, ' ').trim();
    if (txt) return txt;
    return (el.getAttribute('title') || el.getAttribute('name') || el.getAttribute('alt') || '').trim();
  }

  function visibleTextIn(rootEl) {
    if (!rootEl) return '';
    const walker = document.createTreeWalker(rootEl, NodeFilter.SHOW_TEXT);
    const parts = [];
    let node;
    while ((node = walker.nextNode())) {
      const val = (node.nodeValue || '').replace(/\s+/g, ' ').trim();
      if (!val) continue;
      const parent = node.parentElement;
      if (!parent) continue;
      const pTag = parent.tagName;
      if (pTag === 'SCRIPT' || pTag === 'STYLE' || pTag === 'NOSCRIPT') continue;
      const style = window.getComputedStyle(parent);
      if (!style || style.display === 'none' || style.visibility === 'hidden' || parseFloat(style.opacity || '1') <= 0.01) continue;
      const r = parent.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0) continue;
      if (r.bottom <= 0 || r.right <= 0 || r.top >= ih || r.left >= iw) continue;
      parts.push(val);
    }
    return parts.join(' ').slice(0, 1200);
  }

  function classifyOperations(el, tag, inputType, role, readOnly) {
    if (tag === 'select') return ['SELECT'];
    if (readOnly) return ['CLICK'];
    if (tag === 'input') {
      if (inputType === 'checkbox' || inputType === 'radio' || inputType === 'button' || inputType === 'submit' || inputType === 'reset' || inputType === 'image' || inputType === 'file') {
        return ['CLICK'];
      }
      return ['TYPE_TEXT', 'CLICK'];
    }
    if (tag === 'textarea' || el.isContentEditable) {
      return ['TYPE_TEXT', 'CLICK'];
    }
    if (role === 'textbox' || role === 'searchbox' || role === 'combobox') {
      return ['TYPE_TEXT', 'CLICK'];
    }
    return ['CLICK'];
  }

  function inferRole(el, tag, inputType) {
    const explicit = (el.getAttribute('role') || '').toLowerCase();
    if (explicit) return explicit;
    if (tag === 'input') {
      if (inputType === 'checkbox') return 'checkbox';
      if (inputType === 'radio') return 'radio';
      if (inputType === 'button' || inputType === 'submit' || inputType === 'reset') return 'button';
      return 'textbox';
    }
    if (tag === 'textarea') return 'textbox';
    if (tag === 'button') return 'button';
    if (tag === 'a') return 'link';
    if (tag === 'select') return 'combobox';
    return tag;
  }

  const roots = [];
  collectRoots(document, roots);

  const seen = new Set();
  const controls = [];
  const scopeTextMap = {};

  for (const root of roots) {
    const nodes = root.querySelectorAll(selector);
    for (let i = 0; i < nodes.length; i++) {
      const el = nodes[i];
      if (seen.has(el)) continue;
      seen.add(el);
      if (!isInteractive(el) || !isVisible(el)) continue;

      const r = el.getBoundingClientRect();
      const cx = Math.min(Math.max(r.left + r.width / 2, 1), iw - 1);
      const cy = Math.min(Math.max(r.top + r.height / 2, 1), ih - 1);
      const occluded = isOccluded(el, cx, cy);

      const nodeId = getNodeId(el);
      const jevId = 'n_' + nodeId;
      el.setAttribute('data-jev-id', jevId);

      const tag = el.tagName.toLowerCase();
      const inputType = tag === 'input' ? (el.type || 'text').toLowerCase() : '';
      const role = inferRole(el, tag, inputType);
      const readOnly = !!el.readOnly || el.getAttribute('aria-readonly') === 'true';
      const ops = classifyOperations(el, tag, inputType, role, readOnly);

      let val = '';
      if (inputType === 'password') {
        // Never expose password values in observations or fingerprints.
        val = '';
      } else if ('value' in el && el.value !== undefined && el.value !== null) {
        val = String(el.value);
      } else if (el.isContentEditable) {
        val = (el.innerText || '').trim();
      }

      const opts = [];
      if (tag === 'select' && el.options) {
        for (let j = 0; j < el.options.length && j < 40; j++) {
          const o = el.options[j];
          if (o.disabled) continue;
          opts.push({
            value: String(o.value || ''),
            text: String(o.text || '').trim().slice(0, 80),
            selected: !!o.selected
          });
        }
      }

      const scopeEl = el.closest('form,[role="dialog"],dialog') || document.body;
      const scopeKey = scopeEl ? ('s_' + getNodeId(scopeEl)) : 's_root';
      if (!(scopeKey in scopeTextMap)) {
        scopeTextMap[scopeKey] = visibleTextIn(scopeEl);
      }

      controls.push({
        index: controls.length + 1,
        nodeId: nodeId,
        id: jevId,
        tag: tag,
        type: inputType,
        role: role,
        label: getLabel(el).replace(/\s+/g, ' ').slice(0, 100),
        placeholder: (el.getAttribute('placeholder') || '').slice(0, 80),
        value: val.slice(0, 100),
        href: tag === 'a' ? (el.getAttribute('href') || '').slice(0, 120) : '',
        checked: !!el.checked,
        readOnly: readOnly,
        selected: el.getAttribute('aria-selected') === 'true',
        expanded: el.getAttribute('aria-expanded') || '',
        ariaControls: el.getAttribute('aria-controls') || '',
        operations: ops,
        occluded: occluded,
        scopeKey: scopeKey,
        x: Math.round(cx * 10) / 10,
        y: Math.round(cy * 10) / 10,
        width: Math.round(r.width),
        height: Math.round(r.height),
        options: opts
      });
      if (controls.length >= 120) break;
    }
    if (controls.length >= 120) break;
  }

  const visibleText = visibleTextIn(document.body);

  return {
    url: location.href,
    title: document.title || '',
    viewportWidth: iw,
    viewportHeight: ih,
    scrollX: window.scrollX || 0,
    scrollY: window.scrollY || 0,
    scrollHeight: Math.max(
      document.documentElement ? document.documentElement.scrollHeight : 0,
      document.body ? document.body.scrollHeight : 0
    ),
    pageTextSnippet: visibleText.slice(0, 600),
    visibleText: visibleText,
    scopeTexts: scopeTextMap,
    controls: controls
  };
})()
