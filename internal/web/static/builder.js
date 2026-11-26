document.addEventListener('alpine:init', () => {
  const TYPE_META = {
    short_text: { label: 'Short Text', icon: 'type', desc: 'Single-line answer' },
    long_text: { label: 'Long Text', icon: 'align-left', desc: 'Multi-line paragraph feedback' },
    single_choice: { label: 'Single Choice', icon: 'circle-dot', desc: 'Radio option cards (supports branching)' },
    multiple_choice: { label: 'Multiple Choice', icon: 'check-square', desc: 'Select one or more options' },
    dropdown: { label: 'Dropdown', icon: 'chevrons-up-down', desc: 'Compact select menu' },
    rating: { label: 'Rating Scale', icon: 'star', desc: '1–5 Stars or 1–10 NPS bar' },
  };

  let uidCounter = 1;
  function nextLocalID(prefix) {
    uidCounter += 1;
    return `${prefix}_${Date.now()}_${uidCounter}`;
  }

  function needsOptions(type) {
    return type === 'single_choice' || type === 'multiple_choice' || type === 'dropdown';
  }

  function normalizeQuestion(raw, sIdx, qIdx) {
    const type = TYPE_META[raw.type] ? raw.type : 'short_text';
    const rawOpts = Array.isArray(raw.options) && raw.options.length > 0 ? raw.options : ['Option 1', 'Option 2'];
    const rules = (raw.branch_rules && typeof raw.branch_rules === 'object') ? raw.branch_rules : {};
    const optItems = needsOptions(type)
      ? rawOpts.map((optText) => ({
          text: String(optText),
          target: type === 'single_choice' && rules[optText] ? String(rules[optText]) : '',
        }))
      : [];

    const hasRules = type === 'single_choice' && Object.keys(rules).some((k) => Boolean(rules[k]));
    return {
      id: raw.id || nextLocalID('tmp_q'),
      type,
      label: typeof raw.label === 'string' ? raw.label : '',
      required: Boolean(raw.required),
      optItems,
      ratingScale: raw.ratingScale === 'nps10' ? 'nps10' : 'stars5',
      _branching: hasRules,
      _open: sIdx === 0 && qIdx === 0,
    };
  }

  function normalizeSection(raw, sIdx) {
    const qs = Array.isArray(raw.questions) && raw.questions.length > 0
      ? raw.questions
      : [{ type: 'short_text', label: '', required: false }];
    return {
      id: raw.id || nextLocalID('tmp_sec'),
      title: typeof raw.title === 'string' && raw.title.trim() !== '' ? raw.title : `Section ${sIdx + 1}`,
      description: typeof raw.description === 'string' ? raw.description : '',
      questions: qs.map((q, qIdx) => normalizeQuestion(q, sIdx, qIdx)),
      _addMenuOpen: false,
    };
  }

  function resolveActivePath(sections, singleAnswers) {
    if (!Array.isArray(sections) || sections.length === 0) return [];
    const secByID = new Map();
    const branchTargets = new Set();

    sections.forEach((sec) => {
      secByID.set(sec.id, sec);
      sec.questions.forEach((q) => {
        if (q.type === 'single_choice' && q._branching) {
          q.optItems.forEach((oi) => {
            if (oi.target && oi.target !== sec.id) {
              branchTargets.add(oi.target);
            }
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
      for (const q of sec.questions) {
        if (q.type !== 'single_choice' || !q._branching) continue;
        const ans = String(singleAnswers[q.id] || '').trim();
        if (!ans) continue;
        const match = q.optItems.find((oi) => oi.text.trim() === ans);
        if (match && match.target && secByID.has(match.target) && match.target !== sec.id) {
          return match.target;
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

  Alpine.data('surveyBuilder', (cfg) => {
    if (typeof cfg === 'string') {
      try {
        cfg = JSON.parse(cfg || '{}');
      } catch {
        cfg = {};
      }
    } else if (!cfg) {
      cfg = {};
    }

    const rawSections = Array.isArray(cfg.sections) && cfg.sections.length > 0
      ? cfg.sections
      : [{ title: 'General', questions: [{ type: 'short_text', label: 'What is your name?', required: false }] }];

    return {
      title: cfg.title || '',
      description: cfg.description || '',
      isActive: Boolean(cfg.isActive),
      sections: rawSections.map(normalizeSection),
      builderError: '',
      submitting: false,
      typeMeta: TYPE_META,

      // Live interactive preview state
      previewStep: 0,
      previewValues: {},
      previewMulti: {},
      previewHoverStar: 0,
      previewError: '',
      previewShake: false,
      previewDone: false,

      init() {
        if (this.description.trim() !== '') {
          this.previewStep = -1;
        } else {
          this.previewStep = 0;
        }
        window.addEventListener('pageshow', () => {
          this.submitting = false;
        });
      },

      clearBuilderError() {
        if (this.builderError) {
          this.builderError = '';
        }
      },

      typeLabel(type) {
        return (TYPE_META[type] && TYPE_META[type].label) || type;
      },

      typeIcon(type) {
        return (TYPE_META[type] && TYPE_META[type].icon) || 'type';
      },

      needsOptions,

      get totalQuestionsCount() {
        return this.sections.reduce((acc, sec) => acc + sec.questions.length, 0);
      },

      isBranchTarget(secID) {
        for (const sec of this.sections) {
          for (const q of sec.questions) {
            if (q.type === 'single_choice' && q._branching) {
              if (q.optItems.some((oi) => oi.target === secID && sec.id !== secID)) {
                return true;
              }
            }
          }
        }
        return false;
      },

      availableTargetSections(currentSecIdx) {
        // Any section except the entry section (index 0) and the current section itself
        return this.sections
          .map((sec, idx) => ({ id: sec.id, title: sec.title.trim() || `Section ${idx + 1}`, idx }))
          .filter((item) => item.idx !== currentSecIdx && item.idx > 0);
      },

      addSection() {
        this.builderError = '';
        this.sections.forEach((s) => s.questions.forEach((q) => { q._open = false; }));
        const idx = this.sections.length;
        const newSec = {
          id: nextLocalID('tmp_sec'),
          title: `Section ${idx + 1}`,
          description: '',
          questions: [{
            id: nextLocalID('tmp_q'),
            type: 'short_text',
            label: '',
            required: false,
            optItems: [],
            ratingScale: '',
            _branching: false,
            _open: true,
          }],
          _addMenuOpen: false,
        };
        this.sections.push(newSec);
        this.$nextTick(() => {
          document.getElementById(`sec-title-${idx}`)?.focus();
        });
      },

      moveSectionUp(sIdx) {
        if (sIdx <= 0) return;
        this.clearBuilderError();
        const arr = [...this.sections];
        [arr[sIdx - 1], arr[sIdx]] = [arr[sIdx], arr[sIdx - 1]];
        this.sections = arr;
      },

      moveSectionDown(sIdx) {
        if (sIdx >= this.sections.length - 1) return;
        this.clearBuilderError();
        const arr = [...this.sections];
        [arr[sIdx + 1], arr[sIdx]] = [arr[sIdx], arr[sIdx + 1]];
        this.sections = arr;
      },

      removeSection(sIdx) {
        if (this.sections.length <= 1) return;
        this.clearBuilderError();
        const removedID = this.sections[sIdx].id;
        this.sections.splice(sIdx, 1);
        // Clear any branch_rules pointing to the removed section
        this.sections.forEach((sec) => {
          sec.questions.forEach((q) => {
            q.optItems.forEach((oi) => {
              if (oi.target === removedID) oi.target = '';
            });
          });
        });
        this.clampPreviewStep();
      },

      closeAllAddMenus() {
        this.sections.forEach((s) => { s._addMenuOpen = false; });
      },

      toggleOpen(sIdx, qIdx) {
        const sec = this.sections[sIdx];
        const q = sec && sec.questions[qIdx];
        if (!q) return;
        q._open = !q._open;
        if (q._open) {
          this.focusPreviewQuestionById(q.id);
        }
      },

      addQuestion(sIdx, type) {
        const sec = this.sections[sIdx];
        if (!sec) return;
        sec._addMenuOpen = false;
        this.clearBuilderError();
        this.sections.forEach((s) => s.questions.forEach((q) => { q._open = false; }));

        const q = {
          id: nextLocalID('tmp_q'),
          type,
          label: '',
          required: false,
          optItems: needsOptions(type)
            ? [{ text: 'Option 1', target: '' }, { text: 'Option 2', target: '' }]
            : [],
          ratingScale: type === 'rating' ? 'stars5' : '',
          _branching: false,
          _open: true,
        };
        sec.questions.push(q);
        const newQIdx = sec.questions.length - 1;
        this.focusPreviewQuestionById(q.id);
        this.$nextTick(() => {
          document.getElementById(`q-label-${sIdx}-${newQIdx}`)?.focus();
        });
      },

      moveQuestionUp(sIdx, qIdx) {
        const sec = this.sections[sIdx];
        if (!sec || qIdx <= 0) return;
        this.clearBuilderError();
        const arr = [...sec.questions];
        [arr[qIdx - 1], arr[qIdx]] = [arr[qIdx], arr[qIdx - 1]];
        sec.questions = arr;
      },

      moveQuestionDown(sIdx, qIdx) {
        const sec = this.sections[sIdx];
        if (!sec || qIdx >= sec.questions.length - 1) return;
        this.clearBuilderError();
        const arr = [...sec.questions];
        [arr[qIdx + 1], arr[qIdx]] = [arr[qIdx], arr[qIdx + 1]];
        sec.questions = arr;
      },

      removeQuestion(sIdx, qIdx) {
        const sec = this.sections[sIdx];
        if (!sec || sec.questions.length <= 1) return;
        this.clearBuilderError();
        sec.questions.splice(qIdx, 1);
        this.clampPreviewStep();
      },

      onTypeChange(q) {
        this.clearBuilderError();
        if (needsOptions(q.type)) {
          if (!Array.isArray(q.optItems) || q.optItems.length === 0) {
            q.optItems = [{ text: 'Option 1', target: '' }, { text: 'Option 2', target: '' }];
          }
        } else {
          q.optItems = [];
        }
        if (q.type !== 'single_choice') {
          q._branching = false;
        }
        if (q.type === 'rating' && q.ratingScale !== 'nps10') {
          q.ratingScale = 'stars5';
        }
      },

      onToggleBranching(sec, q) {
        this.clearBuilderError();
        if (q._branching) {
          // Enforce at most one routing question per section
          sec.questions.forEach((other) => {
            if (other !== q) other._branching = false;
          });
        } else {
          q.optItems.forEach((oi) => { oi.target = ''; });
        }
        this.prunePreviewAnswers();
      },

      addOption(q) {
        this.clearBuilderError();
        if (!Array.isArray(q.optItems)) q.optItems = [];
        q.optItems.push({ text: `Option ${q.optItems.length + 1}`, target: '' });
      },

      removeOption(q, optIdx) {
        if (!Array.isArray(q.optItems) || q.optItems.length <= 1) return;
        this.clearBuilderError();
        q.optItems.splice(optIdx, 1);
      },

      // Live Preview with Linear-Merge Branch Resolution
      get previewActiveSteps() {
        const activeSections = resolveActivePath(this.sections, this.previewValues);
        const steps = [];
        activeSections.forEach((sec) => {
          sec.questions.forEach((q) => {
            steps.push({ section: sec, question: q });
          });
        });
        return steps;
      },

      get previewCurrentEntry() {
        const steps = this.previewActiveSteps;
        if (this.previewStep < 0 || this.previewStep >= steps.length) return null;
        return steps[this.previewStep];
      },

      get previewCurrent() {
        return this.previewCurrentEntry ? this.previewCurrentEntry.question : null;
      },

      get previewCurrentSection() {
        return this.previewCurrentEntry ? this.previewCurrentEntry.section : null;
      },

      get previewProgressPct() {
        if (this.previewDone) return 100;
        const steps = this.previewActiveSteps;
        if (steps.length === 0 || this.previewStep < 0) return 0;
        return Math.round(((this.previewStep + 1) / steps.length) * 100);
      },

      focusPreviewQuestionById(qId) {
        this.previewDone = false;
        this.previewError = '';
        // If question is in a branch target section, auto-select a matching routing option in preview
        for (const sec of this.sections) {
          if (sec.questions.some((q) => q.id === qId)) {
            for (const parentSec of this.sections) {
              for (const pq of parentSec.questions) {
                if (pq.type === 'single_choice' && pq._branching) {
                  const match = pq.optItems.find((oi) => oi.target === sec.id && oi.text.trim() !== '');
                  if (match) {
                    this.previewValues[pq.id] = match.text.trim();
                  }
                }
              }
            }
            break;
          }
        }
        const idx = this.previewActiveSteps.findIndex((st) => st.question.id === qId);
        if (idx >= 0) {
          this.previewStep = idx;
        }
      },

      clampPreviewStep() {
        const steps = this.previewActiveSteps;
        if (this.previewStep >= steps.length) {
          this.previewStep = Math.max(0, steps.length - 1);
        }
      },

      prunePreviewAnswers() {
        const activeIDs = new Set(this.previewActiveSteps.map((st) => st.question.id));
        Object.keys(this.previewValues).forEach((qid) => {
          if (!activeIDs.has(qid)) delete this.previewValues[qid];
        });
        Object.keys(this.previewMulti).forEach((qid) => {
          if (!activeIDs.has(qid)) delete this.previewMulti[qid];
        });
      },

      previewEstimatedTime() {
        const n = this.previewActiveSteps.length || this.totalQuestionsCount;
        if (n <= 2) return 'Takes ~15 seconds';
        if (n <= 4) return 'Takes ~30 seconds';
        if (n <= 7) return 'Takes ~1 minute';
        return `Takes ~${Math.ceil(n / 5)} minutes`;
      },

      previewRatingValues(q) {
        return q && q.ratingScale === 'nps10'
          ? ['1', '2', '3', '4', '5', '6', '7', '8', '9', '10']
          : ['1', '2', '3', '4', '5'];
      },

      letter(i) {
        return String.fromCharCode(65 + (i % 26));
      },

      resetPreview() {
        this.previewDone = false;
        this.previewError = '';
        this.previewValues = {};
        this.previewMulti = {};
        this.previewHoverStar = 0;
        this.previewStep = this.description.trim() !== '' ? -1 : 0;
      },

      previewSelectSingle(qId, optText) {
        this.previewValues[qId] = optText;
        this.previewError = '';
        this.prunePreviewAnswers();
        if (this.previewStep < this.previewActiveSteps.length - 1) {
          setTimeout(() => this.previewNext(), 240);
        }
      },

      previewToggleMulti(qId, optText) {
        if (!this.previewMulti[qId]) this.previewMulti[qId] = {};
        this.previewMulti[qId][optText] = !this.previewMulti[qId][optText];
        this.previewError = '';
      },

      previewIsMulti(qId, optText) {
        return Boolean(this.previewMulti[qId] && this.previewMulti[qId][optText]);
      },

      previewPrev() {
        this.previewError = '';
        const min = this.description.trim() !== '' ? -1 : 0;
        if (this.previewStep > min) this.previewStep -= 1;
      },

      previewNext() {
        const q = this.previewCurrent;
        if (q && q.required) {
          let valid = true;
          if (q.type === 'multiple_choice') {
            const m = this.previewMulti[q.id] || {};
            valid = Object.values(m).some(Boolean);
          } else {
            valid = String(this.previewValues[q.id] || '').trim() !== '';
          }
          if (!valid) {
            this.previewError = 'This field is required.';
            this.previewShake = false;
            this.$nextTick(() => {
              this.previewShake = true;
              setTimeout(() => { this.previewShake = false; }, 340);
            });
            return;
          }
        }
        this.previewError = '';
        if (this.previewStep < this.previewActiveSteps.length - 1) {
          this.previewStep += 1;
        } else {
          this.previewDone = true;
        }
      },

      handleSubmit(e) {
        if (this.submitting) {
          e.preventDefault();
          return;
        }

        this.builderError = '';
        let isValid = false;

        try {
          if (!this.title.trim()) {
            e.preventDefault();
            this.builderError = 'Survey title is required.';
            document.getElementById('survey-title')?.focus();
            return;
          }
          if (this.sections.length === 0) {
            e.preventDefault();
            this.builderError = 'Please add at least one section.';
            return;
          }

          const payload = [];
          for (let sIdx = 0; sIdx < this.sections.length; sIdx++) {
            const sec = this.sections[sIdx];
            if (!sec.questions || sec.questions.length === 0) {
              e.preventDefault();
              this.builderError = `Section ${sIdx + 1} must have at least one question.`;
              return;
            }

            let routingCount = 0;
            const serializedQs = [];
            for (let qIdx = 0; qIdx < sec.questions.length; qIdx++) {
              const q = sec.questions[qIdx];
              const label = (q.label || '').trim();
              if (!label) {
                e.preventDefault();
                q._open = true;
                this.builderError = `Question ${qIdx + 1} in "${sec.title || `Section ${sIdx + 1}`}" is missing a prompt.`;
                this.$nextTick(() => document.getElementById(`q-label-${sIdx}-${qIdx}`)?.focus());
                return;
              }

              const item = {
                id: q.id.startsWith('tmp_') ? '' : q.id,
                type: q.type,
                label,
                required: Boolean(q.required),
              };

              if (needsOptions(q.type)) {
                const opts = [];
                const rules = {};
                const seen = new Set();
                for (const oi of q.optItems || []) {
                  const t = (oi.text || '').trim();
                  if (!t || seen.has(t)) continue;
                  seen.add(t);
                  opts.push(t);
                  if (q.type === 'single_choice' && q._branching && oi.target && oi.target !== sec.id) {
                    rules[t] = oi.target;
                  }
                }
                if (opts.length === 0) {
                  e.preventDefault();
                  q._open = true;
                  this.builderError = `Question "${label}" needs at least one non-empty option.`;
                  return;
                }
                item.options = opts;
                if (q.type === 'single_choice' && q._branching && Object.keys(rules).length > 0) {
                  routingCount += 1;
                  if (routingCount > 1) {
                    e.preventDefault();
                    q._open = true;
                    this.builderError = `Section "${sec.title || `Section ${sIdx + 1}`}" can only have one branching question.`;
                    return;
                  }
                  item.branch_rules = rules;
                }
              }

              if (q.type === 'rating') {
                item.ratingScale = q.ratingScale === 'nps10' ? 'nps10' : 'stars5';
              }
              serializedQs.push(item);
            }

            payload.push({
              id: sec.id,
              title: (sec.title || '').trim() || `Section ${sIdx + 1}`,
              description: (sec.description || '').trim(),
              questions: serializedQs,
            });
          }

          this.$refs.schemaInput.value = JSON.stringify(payload);
          isValid = true;
          this.submitting = true;
        } catch {
          e.preventDefault();
          isValid = false;
          this.builderError = 'Could not prepare survey data. Please try again.';
        } finally {
          if (!isValid) {
            this.submitting = false;
          }
        }
      },
    };
  });
});
