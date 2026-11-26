function attachDialogLightDismiss(dialog) {
  if (!dialog || 'closedBy' in HTMLDialogElement.prototype) return;
  dialog.addEventListener('click', (event) => {
    if (event.target !== dialog) return;
    const rect = dialog.getBoundingClientRect();
    const inside =
      rect.top <= event.clientY &&
      event.clientY <= rect.top + rect.height &&
      rect.left <= event.clientX &&
      event.clientX <= rect.left + rect.width;
    if (!inside) {
      dialog.close();
    }
  });
}

document.addEventListener('alpine:init', () => {
  Alpine.data('usersAdmin', (rawPayload) => {
    let payload = {};
    try {
      payload = JSON.parse(rawPayload || '{}');
    } catch {
      payload = {};
    }

    return {
      csrfToken: payload.csrfToken || '',
      rows: Array.isArray(payload.rows) ? payload.rows : [],
      search: '',
      filter: 'all',
      pageSize: 15,
      page: 1,
      bannerOpen: true,
      openRow: null,
      menuStyle: '',
      editingUser: null,
      editNameValue: '',
      _inviteDialog: null,
      _editNameDialog: null,
      _scrollHandler: null,

      init() {
        this._inviteDialog = this.$refs.inviteDialog || null;
        this._editNameDialog = this.$refs.editNameDialog || document.getElementById('edit-name-dialog');
        attachDialogLightDismiss(this._inviteDialog);
        attachDialogLightDismiss(this._editNameDialog);

        if (payload.openInviteModal) {
          this.$nextTick(() => this.openInviteModal());
        }

        this._scrollHandler = () => {
          if (this.openRow) this.closeMenu();
        };
        window.addEventListener('scroll', this._scrollHandler, { passive: true });
        window.addEventListener('resize', this._scrollHandler, { passive: true });
      },

      destroy() {
        if (this._scrollHandler) {
          window.removeEventListener('scroll', this._scrollHandler);
          window.removeEventListener('resize', this._scrollHandler);
        }
      },

      get counts() {
        let admins = 0;
        let members = 0;
        let pending = 0;
        for (const r of this.rows) {
          if (r.kind === 'invite') {
            pending++;
          } else if (r.role === 'admin') {
            admins++;
          } else {
            members++;
          }
        }
        return {
          all: this.rows.length,
          admins,
          members,
          pending,
        };
      },

      get filteredRows() {
        const q = this.search.trim().toLowerCase();
        return this.rows.filter((r) => {
          if (this.filter === 'admins' && (r.kind !== 'user' || r.role !== 'admin')) return false;
          if (this.filter === 'members' && (r.kind !== 'user' || r.role !== 'member')) return false;
          if (this.filter === 'pending' && r.kind !== 'invite') return false;
          if (q) {
            const nameMatch = (r.name || '').toLowerCase().includes(q);
            const emailMatch = (r.email || '').toLowerCase().includes(q);
            if (!nameMatch && !emailMatch) return false;
          }
          return true;
        });
      },

      get totalFiltered() {
        return this.filteredRows.length;
      },

      get totalPages() {
        return Math.max(1, Math.ceil(this.totalFiltered / this.pageSize));
      },

      get currentPage() {
        if (this.page > this.totalPages) return this.totalPages;
        if (this.page < 1) return 1;
        return this.page;
      },

      get paginatedRows() {
        const start = (this.currentPage - 1) * this.pageSize;
        return this.filteredRows.slice(start, start + this.pageSize);
      },

      get rangeStart() {
        if (this.totalFiltered === 0) return 0;
        return (this.currentPage - 1) * this.pageSize + 1;
      },

      get rangeEnd() {
        return Math.min(this.totalFiltered, this.currentPage * this.pageSize);
      },

      get pageNumbers() {
        const total = this.totalPages;
        const out = [];
        for (let i = 1; i <= total; i++) {
          out.push(i);
        }
        return out;
      },

      setFilter(next) {
        this.filter = next;
        this.page = 1;
        this.closeMenu();
      },

      resetFilters() {
        this.search = '';
        this.filter = 'all';
        this.page = 1;
        this.closeMenu();
      },

      goToPage(p) {
        if (p < 1 || p > this.totalPages) return;
        this.page = p;
        this.closeMenu();
      },

      openInviteModal() {
        this.closeMenu();
        const dialog = this._inviteDialog || this.$refs.inviteDialog;
        if (dialog && !dialog.open) {
          dialog.showModal();
        }
      },

      closeInviteModal() {
        const dialog = this._inviteDialog || this.$refs.inviteDialog;
        if (dialog && dialog.open) {
          dialog.close();
        }
      },

      openEditNameModal(row) {
        const dialog = this._editNameDialog || this.$refs.editNameDialog || document.getElementById('edit-name-dialog');
        this.editingUser = row;
        this.editNameValue = row ? (row.name || '') : '';
        this.closeMenu();
        if (dialog && !dialog.open) {
          dialog.showModal();
        }
        this.$nextTick(() => {
          const inp = document.getElementById('edit-user-name');
          if (inp) {
            inp.focus();
            inp.select();
          }
        });
      },

      closeEditNameModal() {
        const dialog = this._editNameDialog || this.$refs.editNameDialog || document.getElementById('edit-name-dialog');
        if (dialog && dialog.open) {
          dialog.close();
        }
      },

      toggleMenu(row, triggerEl) {
        if (this.openRow && this.openRow.key === row.key) {
          this.closeMenu();
          return;
        }
        const rect = triggerEl.getBoundingClientRect();
        const rightPx = Math.max(12, Math.round(window.innerWidth - rect.right));
        const spaceBelow = window.innerHeight - rect.bottom;
        const openUp = spaceBelow < 210 && rect.top > 210;
        if (openUp) {
          const bottomPx = Math.max(12, Math.round(window.innerHeight - rect.top + 6));
          this.menuStyle = `right:${rightPx}px;bottom:${bottomPx}px;top:auto;`;
        } else {
          const topPx = Math.max(12, Math.round(rect.bottom + 6));
          this.menuStyle = `right:${rightPx}px;top:${topPx}px;bottom:auto;`;
        }
        this.openRow = row;
      },

      closeMenu() {
        this.openRow = null;
      },

      async copyText(text, label) {
        if (!text) return;
        try {
          await navigator.clipboard.writeText(text);
          if (typeof window.showToast === 'function') {
            window.showToast(label || 'Link copied to clipboard');
          }
        } catch {
          window.prompt('Copy link:', text);
        }
        this.closeMenu();
      },

      submitPost(action, fields, confirmMsg) {
        if (!action) return;
        if (confirmMsg && !window.confirm(confirmMsg)) {
          return;
        }
        const form = document.createElement('form');
        form.method = 'POST';
        form.action = action;

        const addField = (name, val) => {
          const inp = document.createElement('input');
          inp.type = 'hidden';
          inp.name = name;
          inp.value = val;
          form.appendChild(inp);
        };

        addField('csrf_token', this.csrfToken);
        if (fields) {
          for (const [k, v] of Object.entries(fields)) {
            addField(k, v);
          }
        }
        document.body.appendChild(form);
        form.submit();
      },
    };
  });
});
