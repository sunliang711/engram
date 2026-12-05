(function () {
  // 来自 Go 内置 zoneinfo.zip 的完整 IANA 时区名称，包含兼容别名；UTC 置顶便于选择。
  const TIME_ZONE_OPTIONS = [
    'UTC',
    'Africa/Abidjan',
    'Africa/Accra',
    'Africa/Addis_Ababa',
    'Africa/Algiers',
    'Africa/Asmara',
    'Africa/Asmera',
    'Africa/Bamako',
    'Africa/Bangui',
    'Africa/Banjul',
    'Africa/Bissau',
    'Africa/Blantyre',
    'Africa/Brazzaville',
    'Africa/Bujumbura',
    'Africa/Cairo',
    'Africa/Casablanca',
    'Africa/Ceuta',
    'Africa/Conakry',
    'Africa/Dakar',
    'Africa/Dar_es_Salaam',
    'Africa/Djibouti',
    'Africa/Douala',
    'Africa/El_Aaiun',
    'Africa/Freetown',
    'Africa/Gaborone',
    'Africa/Harare',
    'Africa/Johannesburg',
    'Africa/Juba',
    'Africa/Kampala',
    'Africa/Khartoum',
    'Africa/Kigali',
    'Africa/Kinshasa',
    'Africa/Lagos',
    'Africa/Libreville',
    'Africa/Lome',
    'Africa/Luanda',
    'Africa/Lubumbashi',
    'Africa/Lusaka',
    'Africa/Malabo',
    'Africa/Maputo',
    'Africa/Maseru',
    'Africa/Mbabane',
    'Africa/Mogadishu',
    'Africa/Monrovia',
    'Africa/Nairobi',
    'Africa/Ndjamena',
    'Africa/Niamey',
    'Africa/Nouakchott',
    'Africa/Ouagadougou',
    'Africa/Porto-Novo',
    'Africa/Sao_Tome',
    'Africa/Timbuktu',
    'Africa/Tripoli',
    'Africa/Tunis',
    'Africa/Windhoek',
    'America/Adak',
    'America/Anchorage',
    'America/Anguilla',
    'America/Antigua',
    'America/Araguaina',
    'America/Argentina/Buenos_Aires',
    'America/Argentina/Catamarca',
    'America/Argentina/ComodRivadavia',
    'America/Argentina/Cordoba',
    'America/Argentina/Jujuy',
    'America/Argentina/La_Rioja',
    'America/Argentina/Mendoza',
    'America/Argentina/Rio_Gallegos',
    'America/Argentina/Salta',
    'America/Argentina/San_Juan',
    'America/Argentina/San_Luis',
    'America/Argentina/Tucuman',
    'America/Argentina/Ushuaia',
    'America/Aruba',
    'America/Asuncion',
    'America/Atikokan',
    'America/Atka',
    'America/Bahia',
    'America/Bahia_Banderas',
    'America/Barbados',
    'America/Belem',
    'America/Belize',
    'America/Blanc-Sablon',
    'America/Boa_Vista',
    'America/Bogota',
    'America/Boise',
    'America/Buenos_Aires',
    'America/Cambridge_Bay',
    'America/Campo_Grande',
    'America/Cancun',
    'America/Caracas',
    'America/Catamarca',
    'America/Cayenne',
    'America/Cayman',
    'America/Chicago',
    'America/Chihuahua',
    'America/Ciudad_Juarez',
    'America/Coral_Harbour',
    'America/Cordoba',
    'America/Costa_Rica',
    'America/Coyhaique',
    'America/Creston',
    'America/Cuiaba',
    'America/Curacao',
    'America/Danmarkshavn',
    'America/Dawson',
    'America/Dawson_Creek',
    'America/Denver',
    'America/Detroit',
    'America/Dominica',
    'America/Edmonton',
    'America/Eirunepe',
    'America/El_Salvador',
    'America/Ensenada',
    'America/Fort_Nelson',
    'America/Fort_Wayne',
    'America/Fortaleza',
    'America/Glace_Bay',
    'America/Godthab',
    'America/Goose_Bay',
    'America/Grand_Turk',
    'America/Grenada',
    'America/Guadeloupe',
    'America/Guatemala',
    'America/Guayaquil',
    'America/Guyana',
    'America/Halifax',
    'America/Havana',
    'America/Hermosillo',
    'America/Indiana/Indianapolis',
    'America/Indiana/Knox',
    'America/Indiana/Marengo',
    'America/Indiana/Petersburg',
    'America/Indiana/Tell_City',
    'America/Indiana/Vevay',
    'America/Indiana/Vincennes',
    'America/Indiana/Winamac',
    'America/Indianapolis',
    'America/Inuvik',
    'America/Iqaluit',
    'America/Jamaica',
    'America/Jujuy',
    'America/Juneau',
    'America/Kentucky/Louisville',
    'America/Kentucky/Monticello',
    'America/Knox_IN',
    'America/Kralendijk',
    'America/La_Paz',
    'America/Lima',
    'America/Los_Angeles',
    'America/Louisville',
    'America/Lower_Princes',
    'America/Maceio',
    'America/Managua',
    'America/Manaus',
    'America/Marigot',
    'America/Martinique',
    'America/Matamoros',
    'America/Mazatlan',
    'America/Mendoza',
    'America/Menominee',
    'America/Merida',
    'America/Metlakatla',
    'America/Mexico_City',
    'America/Miquelon',
    'America/Moncton',
    'America/Monterrey',
    'America/Montevideo',
    'America/Montreal',
    'America/Montserrat',
    'America/Nassau',
    'America/New_York',
    'America/Nipigon',
    'America/Nome',
    'America/Noronha',
    'America/North_Dakota/Beulah',
    'America/North_Dakota/Center',
    'America/North_Dakota/New_Salem',
    'America/Nuuk',
    'America/Ojinaga',
    'America/Panama',
    'America/Pangnirtung',
    'America/Paramaribo',
    'America/Phoenix',
    'America/Port-au-Prince',
    'America/Port_of_Spain',
    'America/Porto_Acre',
    'America/Porto_Velho',
    'America/Puerto_Rico',
    'America/Punta_Arenas',
    'America/Rainy_River',
    'America/Rankin_Inlet',
    'America/Recife',
    'America/Regina',
    'America/Resolute',
    'America/Rio_Branco',
    'America/Rosario',
    'America/Santa_Isabel',
    'America/Santarem',
    'America/Santiago',
    'America/Santo_Domingo',
    'America/Sao_Paulo',
    'America/Scoresbysund',
    'America/Shiprock',
    'America/Sitka',
    'America/St_Barthelemy',
    'America/St_Johns',
    'America/St_Kitts',
    'America/St_Lucia',
    'America/St_Thomas',
    'America/St_Vincent',
    'America/Swift_Current',
    'America/Tegucigalpa',
    'America/Thule',
    'America/Thunder_Bay',
    'America/Tijuana',
    'America/Toronto',
    'America/Tortola',
    'America/Vancouver',
    'America/Virgin',
    'America/Whitehorse',
    'America/Winnipeg',
    'America/Yakutat',
    'America/Yellowknife',
    'Antarctica/Casey',
    'Antarctica/Davis',
    'Antarctica/DumontDUrville',
    'Antarctica/Macquarie',
    'Antarctica/Mawson',
    'Antarctica/McMurdo',
    'Antarctica/Palmer',
    'Antarctica/Rothera',
    'Antarctica/South_Pole',
    'Antarctica/Syowa',
    'Antarctica/Troll',
    'Antarctica/Vostok',
    'Arctic/Longyearbyen',
    'Asia/Aden',
    'Asia/Almaty',
    'Asia/Amman',
    'Asia/Anadyr',
    'Asia/Aqtau',
    'Asia/Aqtobe',
    'Asia/Ashgabat',
    'Asia/Ashkhabad',
    'Asia/Atyrau',
    'Asia/Baghdad',
    'Asia/Bahrain',
    'Asia/Baku',
    'Asia/Bangkok',
    'Asia/Barnaul',
    'Asia/Beirut',
    'Asia/Bishkek',
    'Asia/Brunei',
    'Asia/Calcutta',
    'Asia/Chita',
    'Asia/Choibalsan',
    'Asia/Chongqing',
    'Asia/Chungking',
    'Asia/Colombo',
    'Asia/Dacca',
    'Asia/Damascus',
    'Asia/Dhaka',
    'Asia/Dili',
    'Asia/Dubai',
    'Asia/Dushanbe',
    'Asia/Famagusta',
    'Asia/Gaza',
    'Asia/Harbin',
    'Asia/Hebron',
    'Asia/Ho_Chi_Minh',
    'Asia/Hong_Kong',
    'Asia/Hovd',
    'Asia/Irkutsk',
    'Asia/Istanbul',
    'Asia/Jakarta',
    'Asia/Jayapura',
    'Asia/Jerusalem',
    'Asia/Kabul',
    'Asia/Kamchatka',
    'Asia/Karachi',
    'Asia/Kashgar',
    'Asia/Kathmandu',
    'Asia/Katmandu',
    'Asia/Khandyga',
    'Asia/Kolkata',
    'Asia/Krasnoyarsk',
    'Asia/Kuala_Lumpur',
    'Asia/Kuching',
    'Asia/Kuwait',
    'Asia/Macao',
    'Asia/Macau',
    'Asia/Magadan',
    'Asia/Makassar',
    'Asia/Manila',
    'Asia/Muscat',
    'Asia/Nicosia',
    'Asia/Novokuznetsk',
    'Asia/Novosibirsk',
    'Asia/Omsk',
    'Asia/Oral',
    'Asia/Phnom_Penh',
    'Asia/Pontianak',
    'Asia/Pyongyang',
    'Asia/Qatar',
    'Asia/Qostanay',
    'Asia/Qyzylorda',
    'Asia/Rangoon',
    'Asia/Riyadh',
    'Asia/Saigon',
    'Asia/Sakhalin',
    'Asia/Samarkand',
    'Asia/Seoul',
    'Asia/Shanghai',
    'Asia/Singapore',
    'Asia/Srednekolymsk',
    'Asia/Taipei',
    'Asia/Tashkent',
    'Asia/Tbilisi',
    'Asia/Tehran',
    'Asia/Tel_Aviv',
    'Asia/Thimbu',
    'Asia/Thimphu',
    'Asia/Tokyo',
    'Asia/Tomsk',
    'Asia/Ujung_Pandang',
    'Asia/Ulaanbaatar',
    'Asia/Ulan_Bator',
    'Asia/Urumqi',
    'Asia/Ust-Nera',
    'Asia/Vientiane',
    'Asia/Vladivostok',
    'Asia/Yakutsk',
    'Asia/Yangon',
    'Asia/Yekaterinburg',
    'Asia/Yerevan',
    'Atlantic/Azores',
    'Atlantic/Bermuda',
    'Atlantic/Canary',
    'Atlantic/Cape_Verde',
    'Atlantic/Faeroe',
    'Atlantic/Faroe',
    'Atlantic/Jan_Mayen',
    'Atlantic/Madeira',
    'Atlantic/Reykjavik',
    'Atlantic/South_Georgia',
    'Atlantic/St_Helena',
    'Atlantic/Stanley',
    'Australia/ACT',
    'Australia/Adelaide',
    'Australia/Brisbane',
    'Australia/Broken_Hill',
    'Australia/Canberra',
    'Australia/Currie',
    'Australia/Darwin',
    'Australia/Eucla',
    'Australia/Hobart',
    'Australia/LHI',
    'Australia/Lindeman',
    'Australia/Lord_Howe',
    'Australia/Melbourne',
    'Australia/NSW',
    'Australia/North',
    'Australia/Perth',
    'Australia/Queensland',
    'Australia/South',
    'Australia/Sydney',
    'Australia/Tasmania',
    'Australia/Victoria',
    'Australia/West',
    'Australia/Yancowinna',
    'Brazil/Acre',
    'Brazil/DeNoronha',
    'Brazil/East',
    'Brazil/West',
    'CET',
    'CST6CDT',
    'Canada/Atlantic',
    'Canada/Central',
    'Canada/Eastern',
    'Canada/Mountain',
    'Canada/Newfoundland',
    'Canada/Pacific',
    'Canada/Saskatchewan',
    'Canada/Yukon',
    'Chile/Continental',
    'Chile/EasterIsland',
    'Cuba',
    'EET',
    'EST',
    'EST5EDT',
    'Egypt',
    'Eire',
    'Etc/GMT',
    'Etc/GMT+0',
    'Etc/GMT+1',
    'Etc/GMT+10',
    'Etc/GMT+11',
    'Etc/GMT+12',
    'Etc/GMT+2',
    'Etc/GMT+3',
    'Etc/GMT+4',
    'Etc/GMT+5',
    'Etc/GMT+6',
    'Etc/GMT+7',
    'Etc/GMT+8',
    'Etc/GMT+9',
    'Etc/GMT-0',
    'Etc/GMT-1',
    'Etc/GMT-10',
    'Etc/GMT-11',
    'Etc/GMT-12',
    'Etc/GMT-13',
    'Etc/GMT-14',
    'Etc/GMT-2',
    'Etc/GMT-3',
    'Etc/GMT-4',
    'Etc/GMT-5',
    'Etc/GMT-6',
    'Etc/GMT-7',
    'Etc/GMT-8',
    'Etc/GMT-9',
    'Etc/GMT0',
    'Etc/Greenwich',
    'Etc/UCT',
    'Etc/UTC',
    'Etc/Universal',
    'Etc/Zulu',
    'Europe/Amsterdam',
    'Europe/Andorra',
    'Europe/Astrakhan',
    'Europe/Athens',
    'Europe/Belfast',
    'Europe/Belgrade',
    'Europe/Berlin',
    'Europe/Bratislava',
    'Europe/Brussels',
    'Europe/Bucharest',
    'Europe/Budapest',
    'Europe/Busingen',
    'Europe/Chisinau',
    'Europe/Copenhagen',
    'Europe/Dublin',
    'Europe/Gibraltar',
    'Europe/Guernsey',
    'Europe/Helsinki',
    'Europe/Isle_of_Man',
    'Europe/Istanbul',
    'Europe/Jersey',
    'Europe/Kaliningrad',
    'Europe/Kiev',
    'Europe/Kirov',
    'Europe/Kyiv',
    'Europe/Lisbon',
    'Europe/Ljubljana',
    'Europe/London',
    'Europe/Luxembourg',
    'Europe/Madrid',
    'Europe/Malta',
    'Europe/Mariehamn',
    'Europe/Minsk',
    'Europe/Monaco',
    'Europe/Moscow',
    'Europe/Nicosia',
    'Europe/Oslo',
    'Europe/Paris',
    'Europe/Podgorica',
    'Europe/Prague',
    'Europe/Riga',
    'Europe/Rome',
    'Europe/Samara',
    'Europe/San_Marino',
    'Europe/Sarajevo',
    'Europe/Saratov',
    'Europe/Simferopol',
    'Europe/Skopje',
    'Europe/Sofia',
    'Europe/Stockholm',
    'Europe/Tallinn',
    'Europe/Tirane',
    'Europe/Tiraspol',
    'Europe/Ulyanovsk',
    'Europe/Uzhgorod',
    'Europe/Vaduz',
    'Europe/Vatican',
    'Europe/Vienna',
    'Europe/Vilnius',
    'Europe/Volgograd',
    'Europe/Warsaw',
    'Europe/Zagreb',
    'Europe/Zaporozhye',
    'Europe/Zurich',
    'Factory',
    'GB',
    'GB-Eire',
    'GMT',
    'GMT+0',
    'GMT-0',
    'GMT0',
    'Greenwich',
    'HST',
    'Hongkong',
    'Iceland',
    'Indian/Antananarivo',
    'Indian/Chagos',
    'Indian/Christmas',
    'Indian/Cocos',
    'Indian/Comoro',
    'Indian/Kerguelen',
    'Indian/Mahe',
    'Indian/Maldives',
    'Indian/Mauritius',
    'Indian/Mayotte',
    'Indian/Reunion',
    'Iran',
    'Israel',
    'Jamaica',
    'Japan',
    'Kwajalein',
    'Libya',
    'MET',
    'MST',
    'MST7MDT',
    'Mexico/BajaNorte',
    'Mexico/BajaSur',
    'Mexico/General',
    'NZ',
    'NZ-CHAT',
    'Navajo',
    'PRC',
    'PST8PDT',
    'Pacific/Apia',
    'Pacific/Auckland',
    'Pacific/Bougainville',
    'Pacific/Chatham',
    'Pacific/Chuuk',
    'Pacific/Easter',
    'Pacific/Efate',
    'Pacific/Enderbury',
    'Pacific/Fakaofo',
    'Pacific/Fiji',
    'Pacific/Funafuti',
    'Pacific/Galapagos',
    'Pacific/Gambier',
    'Pacific/Guadalcanal',
    'Pacific/Guam',
    'Pacific/Honolulu',
    'Pacific/Johnston',
    'Pacific/Kanton',
    'Pacific/Kiritimati',
    'Pacific/Kosrae',
    'Pacific/Kwajalein',
    'Pacific/Majuro',
    'Pacific/Marquesas',
    'Pacific/Midway',
    'Pacific/Nauru',
    'Pacific/Niue',
    'Pacific/Norfolk',
    'Pacific/Noumea',
    'Pacific/Pago_Pago',
    'Pacific/Palau',
    'Pacific/Pitcairn',
    'Pacific/Pohnpei',
    'Pacific/Ponape',
    'Pacific/Port_Moresby',
    'Pacific/Rarotonga',
    'Pacific/Saipan',
    'Pacific/Samoa',
    'Pacific/Tahiti',
    'Pacific/Tarawa',
    'Pacific/Tongatapu',
    'Pacific/Truk',
    'Pacific/Wake',
    'Pacific/Wallis',
    'Pacific/Yap',
    'Poland',
    'Portugal',
    'ROC',
    'ROK',
    'Singapore',
    'Turkey',
    'UCT',
    'US/Alaska',
    'US/Aleutian',
    'US/Arizona',
    'US/Central',
    'US/East-Indiana',
    'US/Eastern',
    'US/Hawaii',
    'US/Indiana-Starke',
    'US/Michigan',
    'US/Mountain',
    'US/Pacific',
    'US/Samoa',
    'Universal',
    'W-SU',
    'WET',
    'Zulu',
  ];


  const { t } = window.EngramI18n;
  const pickers = new WeakMap();
  let activePicker = null;
  let sequence = 0;

  // 按当前日期计算偏移，夏令时和非整小时时区都保留实际数值。
  function formatTimezoneOffset(timezone, date = new Date()) {
    try {
      const name = new Intl.DateTimeFormat("en", { timeZone: timezone, timeZoneName: "longOffset" })
        .formatToParts(date).find((part) => part.type === "timeZoneName").value;
      const match = name.match(/([+-])(\d{2}):(\d{2})$/);
      return match ? `UTC ${match[1]}${Number(match[2])}${match[3] === "00" ? "" : ":" + match[3]}` : "UTC +0";
    } catch (_) {
      return "—";
    }
  }

  // 自定义界面共用原字段的取值和事件，保持现有筛选、保存及权限逻辑。
  function createPicker(control, trigger, readOptions, updateTrigger = () => {}) {
    const panel = document.createElement("div");
    panel.className = "custom-select-panel hidden";
    const search = document.createElement("input");
    const isTimezone = control.hasAttribute("data-timezone-select");
    search.type = "search";
    search.className = "custom-select-search";
    search.placeholder = t(isTimezone ? "搜索时区…" : "搜索选项…");
    search.setAttribute("aria-label", search.placeholder);
    search.setAttribute("role", "combobox");
    search.setAttribute("aria-autocomplete", "list");
    search.setAttribute("aria-expanded", "false");
    search.autocomplete = "off";
    const options = document.createElement("div");
    options.id = "custom-select-options-" + ++sequence;
    options.className = "custom-select-options";
    options.setAttribute("role", "listbox");
    trigger.setAttribute("aria-controls", options.id);
    trigger.setAttribute("aria-haspopup", "listbox");
    trigger.setAttribute("aria-expanded", "false");
    search.setAttribute("aria-controls", options.id);
    panel.append(search, options);
    trigger.after(panel);

    let matches = [];
    let activeIndex = -1;

    function close(restoreFocus = false) {
      panel.classList.add("hidden");
      trigger.setAttribute("aria-expanded", "false");
      search.setAttribute("aria-expanded", "false");
      search.removeAttribute("aria-activedescendant");
      if (activePicker === picker) activePicker = null;
      if (restoreFocus && trigger.isConnected) trigger.focus();
    }

    // 固定定位避开表格和抽屉的裁切，并根据视口空间向上或向下展开。
    function position() {
      if (panel.classList.contains("hidden")) return;
      const rect = trigger.getBoundingClientRect();
      if (!trigger.getClientRects().length) return close();
      const below = window.innerHeight - rect.bottom - 14;
      const above = rect.top - 14;
      const opensAbove = below < 180 && above > below;
      const width = Math.min(Math.max(rect.width, 220), window.innerWidth - 16);
      panel.style.width = width + "px";
      panel.style.left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8)) + "px";
      panel.style.maxHeight = Math.max(80, Math.min(320, opensAbove ? above : below)) + "px";
      panel.style.top = opensAbove ? "auto" : rect.bottom + 6 + "px";
      panel.style.bottom = opensAbove ? window.innerHeight - rect.top + 6 + "px" : "auto";
    }

    function activate(index) {
      activeIndex = index;
      Array.from(options.children).forEach((option, i) => option.classList.toggle("active", i === index));
      const active = matches[index] && !matches[index].disabled ? options.children[index] : null;
      if (active) {
        search.setAttribute("aria-activedescendant", active.id);
        active.scrollIntoView({ block: "nearest" });
      } else {
        search.removeAttribute("aria-activedescendant");
      }
    }

    function render() {
      const query = search.value.trim().toLowerCase();
      matches = readOptions().filter((option) =>
        (option.label + " " + option.value + " " + (option.group || "") + " " + (option.detail || "")).toLowerCase().includes(query));
      options.replaceChildren();
      matches.forEach((item, index) => {
        const option = document.createElement("div");
        option.id = options.id + "-" + index;
        option.className = "custom-select-option";
        option.setAttribute("role", "option");
        option.setAttribute("aria-selected", String(item.value === control.value));
        option.setAttribute("aria-disabled", String(!!item.disabled));
        // 点击选项时保留搜索框焦点，避免抽屉接管焦点后提前关闭菜单。
        option.addEventListener("pointerdown", (event) => event.preventDefault());
        const text = document.createElement("span");
        text.className = "custom-select-option-label";
        text.textContent = item.label;
        option.appendChild(text);
        if (item.group) option.title = item.group;
        if (item.value === control.value) {
          const check = document.createElement("span");
          check.setAttribute("aria-hidden", "true");
          check.textContent = "✓";
          option.appendChild(check);
        }
        if (item.detail) {
          const detail = document.createElement("span");
          detail.className = "custom-select-option-detail";
          detail.textContent = item.detail;
          option.appendChild(detail);
        }
        option.addEventListener("click", (event) => {
          event.preventDefault();
          event.stopPropagation();
          select(index);
        });
        options.appendChild(option);
      });
      if (!matches.length) {
        const empty = document.createElement("div");
        empty.className = "custom-select-empty";
        empty.setAttribute("role", "status");
        empty.textContent = t(isTimezone ? "没有匹配的时区" : "没有匹配的选项");
        options.appendChild(empty);
      }
      const selected = query ? -1 : matches.findIndex((item) => item.value === control.value && !item.disabled);
      activate(selected >= 0 ? selected : matches.findIndex((item) => !item.disabled));
    }

    function open() {
      if (control.disabled || control.closest("[inert]")) return;
      if (activePicker) activePicker.close();
      activePicker = picker;
      search.value = "";
      panel.classList.remove("hidden");
      trigger.setAttribute("aria-expanded", "true");
      search.setAttribute("aria-expanded", "true");
      options.setAttribute("aria-label", trigger.getAttribute("aria-label") || control.labels?.[0]?.textContent || t("选项列表"));
      position();
      render();
      search.focus({ preventScroll: true });
    }

    function select(index) {
      const item = matches[index];
      if (!item || item.disabled || control.disabled) return;
      const changed = control.value !== item.value;
      control.value = item.value;
      close(true);
      if (changed) {
        control.dispatchEvent(new Event("input", { bubbles: true }));
        control.dispatchEvent(new Event("change", { bubbles: true }));
      }
    }

    function keydown(event) {
      const opened = !panel.classList.contains("hidden");
      if (event.key === "Escape" && opened) {
        event.preventDefault();
        event.stopPropagation();
        close(true);
      } else if (["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key) &&
        (["ArrowDown", "ArrowUp"].includes(event.key) || event.target === trigger)) {
        event.preventDefault();
        event.stopPropagation();
        if (!opened) return open();
        const enabled = matches.map((item, index) => item.disabled ? -1 : index).filter((index) => index >= 0);
        if (!enabled.length) return;
        const current = enabled.indexOf(activeIndex);
        const next = event.key === "Home" ? 0 : event.key === "End" ? enabled.length - 1
          : (current + (event.key === "ArrowDown" ? 1 : -1) + enabled.length) % enabled.length;
        activate(enabled[next]);
      } else if (event.key === "Enter" || (event.target === trigger && event.key === " ")) {
        event.preventDefault();
        event.stopPropagation();
        if (!opened) open();
        else select(activeIndex);
      }
    }

    function sync() {
      updateTrigger();
      if (control.disabled || !control.isConnected || !trigger.getClientRects().length) close();
      else if (!panel.classList.contains("hidden")) render();
    }

    const picker = { control, trigger, panel, close, open, position, sync };
    trigger.addEventListener("click", () => panel.classList.contains("hidden") ? open() : close());
    trigger.addEventListener("keydown", keydown);
    panel.addEventListener("click", (event) => event.stopPropagation());
    search.addEventListener("keydown", keydown);
    // 搜索文字只用于过滤，不能冒泡成为表单草稿或触发计划预览。
    search.addEventListener("input", (event) => { event.stopPropagation(); render(); });
    search.addEventListener("change", (event) => event.stopPropagation());
    control.addEventListener("input", sync);
    control.addEventListener("change", sync);
    pickers.set(control, picker);
    sync();
    return picker;
  }

  function enhanceSelect(select) {
    if (pickers.has(select) || select.multiple) return;
    const trigger = document.createElement("button");
    trigger.type = "button";
    trigger.id = (select.id || "custom-select-" + ++sequence) + "-trigger";
    trigger.className = "custom-select";
    trigger.setAttribute("role", "combobox");
    const label = document.createElement("span");
    label.className = "custom-select-value";
    trigger.appendChild(label);
    const labels = Array.from(select.labels || []);
    const labelText = labels.map((item) => {
      const clone = item.cloneNode(true);
      clone.querySelectorAll("select, input, button").forEach((child) => child.remove());
      return clone.textContent.trim();
    }).join(" ");
    labels.forEach((item) => { if (item.htmlFor === select.id) item.htmlFor = trigger.id; });
    select.after(trigger);
    select.classList.add("custom-select-native");
    select.tabIndex = -1;
    select.setAttribute("aria-hidden", "true");
    const readOptions = () => Array.from(select.options).filter((option) => !option.hidden).map((option) => ({
      value: option.value, label: option.textContent.trim(),
      group: option.parentElement.tagName === "OPTGROUP" ? option.parentElement.label : "",
      disabled: option.disabled || (option.parentElement.tagName === "OPTGROUP" && option.parentElement.disabled),
    }));
    const picker = createPicker(select, trigger, readOptions, () => {
      label.textContent = select.selectedOptions[0]?.textContent.trim() || t("请选择");
      trigger.disabled = select.disabled;
      trigger.style.cssText = select.style.cssText;
      trigger.classList.toggle("sort-select", select.classList.contains("sort-select"));
      trigger.classList.toggle("hidden", select.hidden || select.classList.contains("hidden"));
      trigger.setAttribute("aria-label", select.getAttribute("aria-label") || labelText || t("选项列表"));
      trigger.setAttribute("aria-required", String(select.required));
      trigger.setAttribute("aria-invalid", String(!select.validity.valid));
      trigger.title = select.title || label.textContent;
    });
    // 程序赋值不会触发 change；逐控件代理取值属性，让刷新和恢复默认立即同步显示。
    ["value", "selectedIndex"].forEach((name) => {
      const descriptor = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, name);
      Object.defineProperty(select, name, {
        configurable: true,
        get() { return descriptor.get.call(this); },
        set(value) { descriptor.set.call(this, value); picker.sync(); },
      });
    });
    select.focus = (options) => trigger.focus(options);
    select.addEventListener("click", (event) => { event.preventDefault(); picker.open(); });
    select.addEventListener("invalid", (event) => {
      event.preventDefault();
      picker.sync();
      trigger.focus();
      picker.open();
    });
  }

  document.querySelectorAll("select").forEach(enhanceSelect);
  document.querySelectorAll("[data-timezone-select]").forEach((input) => createPicker(input, input, () => {
    const values = input.value && !TIME_ZONE_OPTIONS.includes(input.value)
      ? [input.value, ...TIME_ZONE_OPTIONS] : TIME_ZONE_OPTIONS;
    const date = new Date();
    return values.map((zone) => ({ value: zone, label: zone, detail: formatTimezoneOffset(zone, date) }));
  }));

  // 表格权限和筛选选项会动态重绘，监听原字段即可覆盖这些入口。
  new MutationObserver((records) => {
    const changed = new Set();
    records.forEach((record) => {
      const element = record.target.nodeType === Node.ELEMENT_NODE ? record.target : record.target.parentElement;
      const select = element?.closest("select");
      if (select) changed.add(select);
      record.addedNodes.forEach((node) => {
        if (node.nodeType !== Node.ELEMENT_NODE) return;
        if (node.matches("select")) enhanceSelect(node);
        node.querySelectorAll("select").forEach(enhanceSelect);
      });
    });
    changed.forEach((select) => pickers.get(select)?.sync());
    if (activePicker && (!activePicker.control.isConnected || !activePicker.trigger.getClientRects().length)) activePicker.close();
  }).observe(document.body, { subtree: true, childList: true, characterData: true, attributes: true,
    attributeFilter: ["disabled", "selected", "label", "hidden", "required", "class", "style", "aria-label", "inert"] });

  document.addEventListener("pointerdown", (event) => {
    if (activePicker && !activePicker.trigger.contains(event.target) && !activePicker.panel.contains(event.target)) activePicker.close();
  });
  document.addEventListener("focusin", (event) => {
    if (activePicker && !activePicker.trigger.contains(event.target) && !activePicker.panel.contains(event.target)) activePicker.close();
  });
  // reset 事件早于恢复默认值；统一监听，避免动态表格重绘后留下旧控件的监听器。
  document.addEventListener("reset", (event) => {
    setTimeout(() => Array.from(event.target.elements).forEach((control) => pickers.get(control)?.sync()), 0);
  });
  window.addEventListener("resize", () => activePicker?.position());
  window.addEventListener("scroll", (event) => {
    if (activePicker && !activePicker.panel.contains(event.target)) activePicker.position();
  }, true);
})();
