document.addEventListener('alpine:init', () => {
  function resolveActivePath(sections, singleAnswers) {
    if (!Array.isArray(sections) || sections.length === 0) return [];
    const secByID = new Map();
    const branchTargets = new Set();

    sections.forEach((sec) => {
      secByID.set(sec.id, sec);
      (sec.questions || []).forEach((q) => {
        if (q.type === 'single_choice' && q.branch_rules) {
          Object.values(q.branch_rules).forEach((tid) => {
            if (tid && tid !== sec.id) branchTargets.add(tid);
          });
        }
      });
    });

    for (const tid of Array.from(branchTargets)) {
      if (!secByID.has(tid)) branchTargets.delete(tid);
    }

    let mainPath = sections.filter((sec) => !branchTargets.has(sec.id));
    if (mainPath.length === 0) mainPath = [sections[0]];

    const findTarget = (sec) => {
      for (const q of sec.questions || []) {
        if (q.type !== 'single_choice' || !q.branch_rules) continue;
        const ans = String(singleAnswers[q.id] || '').trim();
        if (!ans) continue;
        const tid = q.branch_rules[ans];
        if (tid && secByID.has(tid) && tid !== sec.id) {
          return tid;
        }
      }
      return '';
    };

    const active = [];
    const visited = new Set();
    for (const ms of mainPath) {
      if (visited.has(ms.id)) continue;
      visited.add(ms.id);
      active.push(ms);

      let tid = findTarget(ms);
      while (tid && !visited.has(tid)) {
        const bSec = secByID.get(tid);
        visited.add(bSec.id);
        active.push(bSec);
        tid = findTarget(bSec);
      }
    }
    return active;
  }

  Alpine.data('surveyRunner', (cfg) => {
    if (typeof cfg === 'string') {
      try {
        cfg = JSON.parse(cfg || '{}');
      } catch {
        cfg = {};
      }
    } else if (!cfg) {
      cfg = {};
    }

    return {
      sections: Array.isArray(cfg.sections) ? cfg.sections : [],
      hasWelcome: Boolean(cfg.hasWelcome),
      step: 0,
      values: cfg.values || {},
      multiValues: cfg.multiValues || {},
      errors: cfg.errors || {},
      hoverStar: 0,
      bouncedStar: '',
      shaking: false,
      submitting: false,
      autoTimer: null,

      init() {
        const form = this.$refs.form;
        if (form) {
          form.noValidate = true;
        }

        this.allQuestions.forEach((q) => {
          if (this.values[q.id] === undefined) this.values[q.id] = '';
          if (q.type === 'multiple_choice' && !this.multiValues[q.id]) {
            this.multiValues[q.id] = {};
          }
        });

        const firstErrIdx = this.activeSteps.findIndex((st) => Boolean(this.errors[st.question.id]));
        if (firstErrIdx >= 0) {
          this.step = firstErrIdx;
        } else if (this.hasWelcome) {
          this.step = -1;
        } else {
          this.step = 0;
        }
      },

      get allQuestions() {
        const out = [];
        this.sections.forEach((sec) => {
          (sec.questions || []).forEach((q) => out.push(q));
        });
        return out;
      },

      get questionByID() {
        const map = {};
        this.allQuestions.forEach((q) => { map[q.id] = q; });
        return map;
      },

      get activeSteps() {
        const activeSections = resolveActivePath(this.sections, this.values);
        const steps = [];
        activeSections.forEach((sec) => {
          (sec.questions || []).forEach((q) => {
            steps.push({ section: sec, question: q });
          });
        });
        return steps;
      },

      get currentEntry() {
        const steps = this.activeSteps;
        if (this.step < 0 || this.step >= steps.length) return null;
        return steps[this.step];
      },

      get currentQuestion() {
        return this.currentEntry ? this.currentEntry.question : null;
      },

      get isLastStep() {
        return this.step >= this.activeSteps.length - 1;
      },

      get progressPct() {
        const steps = this.activeSteps;
        if (steps.length === 0) return 100;
        if (this.step < 0) return 0;
        return Math.round(((this.step + 1) / steps.length) * 100);
      },

      stepCounterText(qId) {
        const steps = this.activeSteps;
        const idx = steps.findIndex((st) => st.question.id === qId);
        const num = idx >= 0 ? idx + 1 : 1;
        return `Question ${num} of ${steps.length || 1}`;
      },

      isCurrentQuestion(qId) {
        const q = this.currentQuestion;
        return Boolean(q && q.id === qId);
      },

      pruneOrphanedAnswers() {
        const activeIDs = new Set(this.activeSteps.map((st) => st.question.id));
        Object.keys(this.values).forEach((qid) => {
          if (!activeIDs.has(qid)) {
            this.values[qid] = '';
            delete this.errors[qid];
          }
        });
        Object.keys(this.multiValues).forEach((qid) => {
          if (!activeIDs.has(qid)) {
            this.multiValues[qid] = {};
            delete this.errors[qid];
          }
        });
      },

      start() {
        this.step = 0;
        this.focusCurrentInput();
      },

      prev() {
        clearTimeout(this.autoTimer);
        if (this.step > (this.hasWelcome ? -1 : 0)) {
          this.step -= 1;
          this.hoverStar = 0;
          this.focusCurrentInput();
        }
      },

      next() {
        clearTimeout(this.autoTimer);
        if (!this.validateStep(this.step)) {
          this.triggerShake();
          return;
        }
        if (!this.isLastStep) {
          this.step += 1;
          this.hoverStar = 0;
          this.focusCurrentInput();
        } else {
          this.submitForm();
        }
      },

      selectSingle(qId, opt) {
        this.values[qId] = opt;
        delete this.errors[qId];
        this.pruneOrphanedAnswers();
        clearTimeout(this.autoTimer);
        if (!this.isLastStep) {
          this.autoTimer = setTimeout(() => {
            this.next();
          }, 250);
        }
      },

      isSingleSelectedById(qId, optIdx) {
        const q = this.questionByID[qId];
        if (!q || !Array.isArray(q.options)) return false;
        return this.values[qId] === q.options[optIdx];
      },

      selectSingleById(qId, optIdx) {
        const q = this.questionByID[qId];
        if (!q || !Array.isArray(q.options) || optIdx < 0 || optIdx >= q.options.length) return;
        this.selectSingle(qId, q.options[optIdx]);
      },

      isDropdownSelectedById(qId, optIdx) {
        const q = this.questionByID[qId];
        if (!q || !Array.isArray(q.options)) return false;
        return this.values[qId] === q.options[optIdx];
      },

      selectDropdownById(qId, optIdx) {
        const q = this.questionByID[qId];
        if (!q || !Array.isArray(q.options) || optIdx < 0 || optIdx >= q.options.length) return;
        this.values[qId] = q.options[optIdx];
        delete this.errors[qId];
      },

      toggleMulti(qId, opt) {
        if (!this.multiValues[qId]) this.multiValues[qId] = {};
        this.multiValues[qId][opt] = !this.multiValues[qId][opt];
        const anyChecked = Object.values(this.multiValues[qId]).some(Boolean);
        if (anyChecked) delete this.errors[qId];
      },

      isMultiChecked(qId, opt) {
        return Boolean(this.multiValues[qId] && this.multiValues[qId][opt]);
      },

      isMultiSelectedById(qId, optIdx) {
        const q = this.questionByID[qId];
        if (!q || !Array.isArray(q.options)) return false;
        return this.isMultiChecked(qId, q.options[optIdx]);
      },

      toggleMultiById(qId, optIdx) {
        const q = this.questionByID[qId];
        if (!q || !Array.isArray(q.options) || optIdx < 0 || optIdx >= q.options.length) return;
        this.toggleMulti(qId, q.options[optIdx]);
      },

      selectRating(qId, val) {
        this.values[qId] = String(val);
        delete this.errors[qId];
        this.bouncedStar = `${qId}:${val}`;
        setTimeout(() => {
          if (this.bouncedStar === `${qId}:${val}`) this.bouncedStar = '';
        }, 300);
      },

      clearError(qId) {
        if (this.errors[qId]) delete this.errors[qId];
      },

      validateStep(idx) {
        const entry = this.activeSteps[idx];
        const q = entry && entry.question;
        if (!q) return true;
        if (!q.required) {
          delete this.errors[q.id];
          return true;
        }

        if (q.type === 'multiple_choice') {
          const chosen = this.multiValues[q.id] || {};
          const count = Object.values(chosen).filter(Boolean).length;
          if (count === 0) {
            this.errors[q.id] = 'Please select at least one option.';
            return false;
          }
          delete this.errors[q.id];
          return true;
        }

        const v = String(this.values[q.id] || '').trim();
        if (!v) {
          if (q.type === 'single_choice' || q.type === 'dropdown') {
            this.errors[q.id] = 'Please select an option.';
          } else if (q.type === 'rating') {
            this.errors[q.id] = 'Please select a rating.';
          } else {
            this.errors[q.id] = 'This field is required.';
          }
          return false;
        }
        delete this.errors[q.id];
        return true;
      },

      triggerShake() {
        this.shaking = false;
        this.$nextTick(() => {
          this.shaking = true;
          setTimeout(() => { this.shaking = false; }, 360);
        });
      },

      focusCurrentInput() {
        this.$nextTick(() => {
          const q = this.currentQuestion;
          if (!q) return;
          const stepEl = this.$el.querySelector(`[data-q-id="${q.id}"]`);
          if (!stepEl) return;
          const focusable = stepEl.querySelector('input[type="text"], textarea, select, .fb-dropdown-trigger');
          if (focusable) focusable.focus({ preventScroll: true });
        });
      },

      handleKeydown(e) {
        if (e.isComposing) return;
        const tag = (e.target.tagName || '').toLowerCase();

        if (e.key === 'Enter') {
          if (tag === 'textarea') {
            if (e.metaKey || e.ctrlKey) {
              e.preventDefault();
              this.next();
            }
            return;
          }
          if (this.step === -1) {
            e.preventDefault();
            this.start();
            return;
          }
          if (tag !== 'button') {
            e.preventDefault();
            this.next();
            return;
          }
        }

        const q = this.currentQuestion;
        if (!q || tag === 'input' || tag === 'textarea' || tag === 'select') return;
        if ((q.type === 'single_choice' || q.type === 'multiple_choice') && /^[a-z]$/i.test(e.key)) {
          const idx = e.key.toUpperCase().charCodeAt(0) - 65;
          if (Array.isArray(q.options) && idx >= 0 && idx < q.options.length) {
            e.preventDefault();
            if (q.type === 'single_choice') {
              this.selectSingle(q.id, q.options[idx]);
            } else {
              this.toggleMulti(q.id, q.options[idx]);
            }
          }
        }
      },

      submitForm() {
        const steps = this.activeSteps;
        for (let i = 0; i < steps.length; i++) {
          if (!this.validateStep(i)) {
            this.step = i;
            this.triggerShake();
            return;
          }
        }

        // Disable unvisited question controls so abandoned answers are not submitted
        const activeIDs = new Set(steps.map((st) => st.question.id));
        const form = this.$refs.form;
        if (form) {
          form.querySelectorAll('.fb-step[data-q-id]').forEach((stepEl) => {
            const qId = stepEl.dataset.qId;
            if (!activeIDs.has(qId)) {
              stepEl.querySelectorAll('input, textarea, select').forEach((ctrl) => {
                ctrl.disabled = true;
              });
            }
          });
        }

        this.submitting = true;
        form.submit();
      },
    };
  });
});
