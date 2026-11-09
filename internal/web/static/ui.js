(() => {
  // Делегирование сохраняет подсказки после HTMX-замены строки пассажира.
  let activeHelp = null;
  let pinnedHelp = null;
  let helpTimer;
  function closeHelp() {
    clearTimeout(helpTimer);
    if (!activeHelp) return;
    activeHelp.querySelector('.help-tip').hidden = true;
    activeHelp.querySelector('.info-button')?.setAttribute('aria-expanded', 'false');
    activeHelp = null;
    pinnedHelp = null;
  }
  function openHelp(help) {
    clearTimeout(helpTimer);
    if (activeHelp !== help) closeHelp();
    activeHelp = help;
    const button = help.querySelector('button');
    const tip = help.querySelector('.help-tip');
    button.removeAttribute('title');
    if (button.classList.contains('info-button')) button.setAttribute('aria-expanded', 'true');
    tip.hidden = false;
    const rect = button.getBoundingClientRect();
    tip.style.left = Math.max(12, Math.min(rect.left, window.innerWidth - tip.offsetWidth - 12)) + 'px';
    const below = rect.bottom + 8;
    tip.style.top = (below + tip.offsetHeight < window.innerHeight - 12 ? below : Math.max(12, rect.top - tip.offsetHeight - 8)) + 'px';
  }
  document.addEventListener('pointerover', event => {
    const help = event.target.closest('.help');
    if (help && !help.contains(event.relatedTarget)) openHelp(help);
  });
  document.addEventListener('pointerout', event => {
    const help = event.target.closest('.help');
    if (help && !help.contains(event.relatedTarget) && pinnedHelp !== help && !help.contains(document.activeElement)) helpTimer = setTimeout(closeHelp, 150);
  });
  document.addEventListener('focusin', event => {
    const help = event.target.closest('.help');
    if (help) openHelp(help);
    else closeHelp();
  });
  document.addEventListener('click', event => {
    const help = event.target.closest('.help');
    if (!help) closeHelp();
    else if (event.target.closest('.info-button')) {
      if (pinnedHelp === help) closeHelp();
      else { openHelp(help); pinnedHelp = help; }
    }
  });
  document.addEventListener('keydown', event => { if (event.key === 'Escape') closeHelp(); });
  window.addEventListener('resize', closeHelp);
  document.addEventListener('scroll', () => {
    if (activeHelp && activeHelp.contains(document.activeElement)) openHelp(activeHelp);
    else closeHelp();
  }, true);

  // Обновления других операторов не стирают незавершённый ввод.
  let flightRevision = 0;
  const refreshRevisions = new WeakMap();
  function flightFormBusy() {
    const workspace = document.getElementById('flight-workspace');
    if (!workspace || document.hidden) return true;
    if (workspace.querySelector('.manual-planning[open]')) return true;
    if (workspace.contains(document.activeElement) && document.activeElement.closest('form')) return true;
    return Array.from(workspace.querySelectorAll('input, select, textarea')).some(field => {
      if (field instanceof HTMLSelectElement) {
        const original = Array.from(field.options).find(option => option.defaultSelected) || field.options[0];
        return field.value !== (original?.value || '');
      }
      if (field.type === 'checkbox' || field.type === 'radio') return field.checked !== field.defaultChecked;
      return field.value !== field.defaultValue;
    });
  }
  window.flightCanRefresh = () => !flightFormBusy() && !document.querySelector('#flight-workspace.htmx-request, #flight-workspace .htmx-request');
  document.addEventListener('input', event => { if (event.target.closest('#flight-workspace')) flightRevision++; });
  document.addEventListener('change', event => { if (event.target.closest('#flight-workspace')) flightRevision++; });
  document.addEventListener('toggle', event => { if (event.target.closest('#flight-workspace')) flightRevision++; }, true);
  document.addEventListener('htmx:beforeRequest', event => {
    if (event.detail.elt.id === 'flight-workspace') refreshRevisions.set(event.detail.xhr, flightRevision);
    else if (event.detail.elt.closest('#flight-workspace')) flightRevision++;
  });
  document.addEventListener('htmx:beforeSwap', event => {
    const revision = refreshRevisions.get(event.detail.xhr);
    if (revision !== undefined && (revision !== flightRevision || flightFormBusy())) event.detail.shouldSwap = false;
  });

  const boardDate = document.querySelector('[data-board-date]');
  boardDate?.addEventListener('change', () => {
    if (boardDate.value !== boardDate.defaultValue && boardDate.validity.valid) boardDate.form.requestSubmit();
  });

  const directionSelect = document.querySelector('[data-transfer-direction]');
  if (directionSelect) {
    const updateDirection = () => {
      const outbound = directionSelect.value === 'departure';
      document.querySelector('[data-flight-time-label]').textContent = (outbound ? 'План вылета' : 'План прилёта') + ' (Норильск, UTC+7)';
      document.querySelector('[data-address-label]').textContent = outbound ? 'Адрес забора' : 'Адрес высадки';
      document.querySelector('[data-pickup-field]').hidden = !outbound;
      document.querySelector('[name="pickup_at"]').disabled = !outbound;
    };
    directionSelect.addEventListener('change',updateDirection);
    // При возврате назад браузер восстанавливает значения полей после загрузки страницы.
    window.addEventListener('pageshow', () => setTimeout(updateDirection, 0));
    updateDirection();
  }

  const clock = document.querySelector('[data-airport-clock]');
  if (clock) {
    const timeFormat = new Intl.DateTimeFormat('ru-RU', {timeZone: 'Asia/Krasnoyarsk', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23'});
    const dateFormat = new Intl.DateTimeFormat('ru-RU', {timeZone: 'Asia/Krasnoyarsk', day: '2-digit', month: 'long', year: 'numeric'});
    const time = clock.querySelector('time');
    const date = clock.querySelector('.airport-clock-date');
    function tick() {
      const now = new Date();
      time.textContent = timeFormat.format(now);
      time.dateTime = now.toISOString();
      date.textContent = dateFormat.format(now);
    }
    tick();
    clock.hidden = false;
    setInterval(tick, 1000);
    document.addEventListener('visibilitychange', () => { if (!document.hidden) tick(); });
  }

  const input = document.getElementById('airline');
  if (!input) return;
  const list = document.getElementById('airline-options');
  const feedback = document.getElementById('airline-feedback');
  const options = Array.from(list.querySelectorAll('[role="option"]'));
  let visible = [];
  let current = -1;
  const normalize = text => text.trim().toLocaleLowerCase('ru');
  function activate(index) {
    current = index;
    options.forEach(option => option.setAttribute('aria-selected', 'false'));
    if (visible[current]) {
      visible[current].setAttribute('aria-selected', 'true');
      input.setAttribute('aria-activedescendant', visible[current].id);
      visible[current].scrollIntoView({block: 'nearest'});
    } else input.removeAttribute('aria-activedescendant');
  }
  function closeList() {
    list.hidden = true;
    input.setAttribute('aria-expanded', 'false');
    activate(-1);
  }
  function filter() {
    const query = normalize(input.value);
    visible = options.filter(option => {
      const terms = [option.dataset.name, option.dataset.code, ...option.dataset.aliases.split('|')];
      const match = query !== '' && terms.some(term => normalize(term).startsWith(query));
      option.hidden = !match;
      return match;
    });
    activate(-1);
    list.hidden = visible.length === 0;
    input.setAttribute('aria-expanded', String(!list.hidden));
    feedback.hidden = !query || visible.length > 0 || /^[a-z0-9]{2}$/i.test(query);
  }
  function choose(option) {
    input.value = option.dataset.name + ' · ' + option.dataset.code;
    feedback.hidden = true;
    closeList();
    input.focus();
  }
  input.addEventListener('input', filter);
  input.addEventListener('focus', filter);
  input.addEventListener('keydown', event => {
    if (event.key === 'Escape') { closeList(); return; }
    if (event.key === 'Tab') { closeList(); return; }
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      if (list.hidden) filter();
      if (visible.length) activate(current < 0 ? (event.key === 'ArrowDown' ? 0 : visible.length - 1) : (current + (event.key === 'ArrowDown' ? 1 : visible.length - 1)) % visible.length);
    } else if (event.key === 'Enter' && current >= 0 && !list.hidden) {
      event.preventDefault();
      choose(visible[current]);
    }
  });
  // Не отдаём фокус пункту списка до выбора мышью или касанием.
  list.addEventListener('pointerdown', event => event.preventDefault());
  list.addEventListener('click', event => {
    const option = event.target.closest('[role="option"]');
    if (option) choose(option);
  });
  input.addEventListener('blur', closeList);
})();
