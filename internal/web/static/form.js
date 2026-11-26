(() => {
  // Toast notification manager using popover="manual" where supported + aria-live fallback
  const toastRegion = document.getElementById('toast-region');
  const liveAnnouncer = document.getElementById('live-announcer');

  const announce = (msg) => {
    if (typeof document.ariaNotify === 'function') {
      document.ariaNotify(msg);
      return;
    }
    if (!liveAnnouncer) return;
    liveAnnouncer.textContent = '';
    setTimeout(() => { liveAnnouncer.textContent = msg; }, 50);
  };

  window.showToast = (message) => {
    if (!toastRegion) return;
    announce(message);

    const toast = document.createElement('div');
    toast.className = 'toast-item';
    const supportsPopover = Object.hasOwn(HTMLElement.prototype, 'popover');
    if (supportsPopover) {
      toast.setAttribute('popover', 'manual');
    }

    const iconSpan = document.createElement('span');
    iconSpan.className = 'toast-icon';
    iconSpan.setAttribute('aria-hidden', 'true');
    iconSpan.innerHTML = '<svg class="icon"><use href="/static/lucide.svg#check"></use></svg>';

    const msgSpan = document.createElement('span');
    msgSpan.textContent = message;

    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'toast-close';
    closeBtn.setAttribute('aria-label', 'Dismiss notification');
    closeBtn.innerHTML = '<svg class="icon icon-sm"><use href="/static/lucide.svg#x"></use></svg>';

    toast.append(iconSpan, msgSpan, closeBtn);
    toastRegion.appendChild(toast);

    if (supportsPopover) {
      try { toast.showPopover(); } catch {}
    }
    requestAnimationFrame(() => toast.classList.add('is-visible'));

    let timer = null;
    const dismiss = () => {
      clearTimeout(timer);
      toast.classList.remove('is-visible');
      if (supportsPopover) {
        try { toast.hidePopover(); } catch {}
      }
      setTimeout(() => toast.remove(), 220);
    };

    const startTimer = () => {
      clearTimeout(timer);
      timer = setTimeout(dismiss, 2600);
    };

    closeBtn.addEventListener('click', dismiss);
    toast.addEventListener('mouseenter', () => clearTimeout(timer));
    toast.addEventListener('mouseleave', startTimer);
    toast.addEventListener('focusin', () => clearTimeout(timer));
    toast.addEventListener('focusout', startTimer);

    startTimer();
  };

  // Password show/hide toggle with Lucide icons
  document.querySelectorAll('[data-toggle-password]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const target = document.getElementById(btn.dataset.togglePassword);
      if (!target) return;
      const show = target.type === 'password';
      target.type = show ? 'text' : 'password';
      btn.setAttribute('aria-pressed', show ? 'true' : 'false');
      btn.setAttribute('aria-label', show ? 'Hide password' : 'Show password');
      const useEl = btn.querySelector('use');
      if (useEl) {
        useEl.setAttribute('href', show ? '/static/lucide.svg#eye-off' : '/static/lucide.svg#eye');
      } else {
        btn.textContent = show ? 'Hide' : 'Show';
      }
    });
  });

  // Copy shareable URL buttons + toast feedback
  document.querySelectorAll('[data-copy-url]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const rel = btn.dataset.copyUrl;
      const fullUrl = new URL(rel, window.location.origin).toString();
      try {
        await navigator.clipboard.writeText(fullUrl);
        window.showToast('Survey link copied to clipboard');
        const label = btn.querySelector('[data-copy-label]');
        if (label) {
          const orig = label.textContent;
          label.textContent = 'Copied!';
          setTimeout(() => { label.textContent = orig; }, 1600);
        }
      } catch {
        window.prompt('Copy link:', fullUrl);
      }
    });
  });

  // Copy exact text/URL buttons (invites, reset links) + toast feedback
  document.querySelectorAll('[data-copy-text]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const text = btn.dataset.copyText || '';
      const toastMsg = btn.dataset.copyToast || 'Link copied to clipboard';
      try {
        await navigator.clipboard.writeText(text);
        window.showToast(toastMsg);
        const label = btn.querySelector('[data-copy-label]');
        if (label) {
          const orig = label.textContent;
          label.textContent = 'Copied!';
          setTimeout(() => { label.textContent = orig; }, 1600);
        }
      } catch {
        window.prompt('Copy link:', text);
      }
    });
  });

  // Confirmation dialogs for destructive actions
  document.querySelectorAll('form[data-confirm]').forEach((form) => {
    form.addEventListener('submit', (e) => {
      if (!window.confirm(form.dataset.confirm)) {
        e.preventDefault();
      }
    });
  });

  // Segmented tabs sliding thumb indicator
  document.querySelectorAll('[data-segmented-tabs]').forEach((tabs) => {
    const thumb = tabs.querySelector('.segmented-thumb');
    const active = tabs.querySelector('.segmented-tab.is-active');
    if (!thumb || !active) return;

    const positionThumb = (el) => {
      thumb.style.width = `${el.offsetWidth}px`;
      thumb.style.transform = `translateX(${el.offsetLeft}px)`;
      thumb.style.opacity = '1';
      tabs.classList.add('has-thumb');
    };

    const prevKey = 'branchask_prev_tab_left';
    const prevLeft = sessionStorage.getItem(prevKey);
    const prevWidth = sessionStorage.getItem(prevKey + '_w');
    if (prevLeft !== null && prevWidth !== null) {
      thumb.style.transition = 'none';
      thumb.style.width = `${prevWidth}px`;
      thumb.style.transform = `translateX(${prevLeft}px)`;
      thumb.style.opacity = '1';
      tabs.classList.add('has-thumb');
      requestAnimationFrame(() => {
        thumb.style.transition = '';
        positionThumb(active);
      });
    } else {
      positionThumb(active);
    }

    tabs.querySelectorAll('.segmented-tab').forEach((tab) => {
      tab.addEventListener('click', () => {
        const cur = tabs.querySelector('.segmented-tab.is-active');
        if (cur) {
          sessionStorage.setItem(prevKey, String(cur.offsetLeft));
          sessionStorage.setItem(prevKey + '_w', String(cur.offsetWidth));
        }
      });
    });

    window.addEventListener('resize', () => positionThumb(active));
  });

  // Animate summary horizontal bars after first paint
  if (document.querySelector('.bar-fill')) {
    requestAnimationFrame(() => {
      requestAnimationFrame(() => {
        document.documentElement.classList.add('bars-ready');
      });
    });
  }

  // Accessible validation sync for standard (non-runner) forms
  const linkError = (el, shown) => {
    const errorId = el.dataset.error;
    if (!errorId) return;
    const ids = (el.getAttribute('aria-describedby') || '')
      .split(/\s+/)
      .filter((id) => id && id !== errorId);
    if (shown) ids.push(errorId);
    if (ids.length) el.setAttribute('aria-describedby', ids.join(' '));
    else el.removeAttribute('aria-describedby');
  };

  const flagged = new WeakSet();
  const dirtyState = new WeakMap();
  const supportsUserInvalid = CSS.supports('selector(:user-invalid)');

  const isFieldUserInvalid = (el) => {
    if (supportsUserInvalid) return el.matches(':user-invalid');
    return el.classList.contains('user-invalid-fallback');
  };

  const syncAria = (el) => {
    if (!el.matches?.('input, select, textarea')) return;
    if (el.closest('[data-runner-managed]')) return;
    const invalid = isFieldUserInvalid(el);
    if (invalid) {
      el.setAttribute('aria-invalid', 'true');
      linkError(el, true);
      flagged.add(el);
    } else if (flagged.has(el) || el.getAttribute('aria-invalid') !== 'true') {
      el.setAttribute('aria-invalid', 'false');
      linkError(el, false);
      flagged.delete(el);
    }
  };

  document.querySelectorAll('input, select, textarea').forEach((el) => {
    if (!el.hasAttribute('aria-invalid')) syncAria(el);
  });

  if (!supportsUserInvalid) {
    const updateFallback = (input) => {
      if (input.closest('[data-runner-managed]')) return;
      input.classList.toggle('user-invalid-fallback', !input.validity.valid);
      syncAria(input);
    };
    document.addEventListener('blur', (e) => {
      const input = e.target;
      if (!input.checkValidity) return;
      const state = dirtyState.get(input) || { hasInteracted: false, hasBlurred: false };
      state.hasBlurred = true;
      dirtyState.set(input, state);
      if (state.hasInteracted) updateFallback(input);
    }, true);
    const onEdit = (e) => {
      const input = e.target;
      if (!input.checkValidity) return;
      const state = dirtyState.get(input) || { hasInteracted: false, hasBlurred: false };
      state.hasInteracted = true;
      dirtyState.set(input, state);
      if (state.hasBlurred) updateFallback(input);
    };
    document.addEventListener('input', onEdit);
    document.addEventListener('change', onEdit);
  } else {
    document.addEventListener('blur', (e) => syncAria(e.target), true);
    document.addEventListener('input', (e) => {
      if (e.target.hasAttribute?.('aria-invalid')) syncAria(e.target);
    });
    document.addEventListener('change', (e) => syncAria(e.target), true);
  }

  document.addEventListener('invalid', (e) => {
    const input = e.target;
    if (input.closest('[data-runner-managed]')) return;
    if (!supportsUserInvalid) {
      dirtyState.set(input, { hasInteracted: true, hasBlurred: true });
      input.classList.add('user-invalid-fallback');
    }
    syncAria(input);
  }, true);

  // Prevent double-post on standard forms
  document.querySelectorAll('form:not([data-runner-managed]):not([data-custom-submit])').forEach((form) => {
    form.addEventListener('submit', (e) => {
      if (!e.defaultPrevented && form.checkValidity()) {
        const submitBtn = form.querySelector('button[type="submit"]');
        if (submitBtn) submitBtn.disabled = true;
      }
    });
  });

  // Re-enable submit buttons if restored from bfcache
  window.addEventListener('pageshow', (e) => {
    if (!e.persisted) return;
    document.querySelectorAll('form button[type="submit"][disabled]').forEach((btn) => {
      btn.disabled = false;
    });
  });
})();
