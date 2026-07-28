const elements = {
  notice: document.querySelector('#notice'), player: document.querySelector('#player'),
  config: document.querySelector('#config-form'), test: document.querySelector('#test-form'),
  configVoice: document.querySelector('#config-voice'), testVoice: document.querySelector('#test-voice'),
  testButton: document.querySelector('#test-button'),
};

const controls = ['rate', 'volume', 'pitch'];
let audioURL;

function format(name, value) { return `${value >= 0 ? '+' : ''}${value}${name === 'pitch' ? 'Hz' : '%'}`; }
function parse(value) { return Number.parseInt(value, 10) || 0; }
function id(prefix, name) { return document.querySelector(`#${prefix}-${name}`); }

function setControl(prefix, name, value) {
  const number = parse(value);
  id(prefix, name).value = number;
  id(prefix, `${name}-value`).textContent = format(name, number);
}
function getControl(prefix, name) { return format(name, Number(id(prefix, name).value)); }
function bindControls(prefix) {
  controls.forEach(name => id(prefix, name).addEventListener('input', () => {
    id(prefix, `${name}-value`).textContent = format(name, Number(id(prefix, name).value));
  }));
}
function notice(message, success = false) {
  elements.notice.hidden = !message;
  elements.notice.textContent = message || '';
  elements.notice.classList.toggle('success', success);
}
function populateVoices(voices, currentVoice) {
  for (const select of [elements.configVoice, elements.testVoice]) {
    select.replaceChildren(new Option('请选择声音', ''));
    for (const voice of voices) {
      const name = voice.ShortName || voice.Name;
      if (!name) continue;
      const label = voice.FriendlyName ? `${voice.FriendlyName} (${name})` : name;
      select.add(new Option(label, name));
    }
    select.value = currentVoice || '';
    if (select.value !== (currentVoice || '')) select.value = '';
  }
}
function values(prefix) {
  return { voice: id(prefix, 'voice').value, rate: getControl(prefix, 'rate'), volume: getControl(prefix, 'volume'), pitch: getControl(prefix, 'pitch') };
}
async function responseJSON(response) {
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.error || `请求失败 (${response.status})`);
  return data;
}

async function initialize() {
  try {
    const [config, voices] = await Promise.all([
      fetch('/api/config').then(responseJSON), fetch('/api/voices').then(responseJSON),
    ]);
    populateVoices(voices, config.voice);
    for (const prefix of ['config', 'test']) controls.forEach(name => setControl(prefix, name, config[name]));
  } catch (error) { notice(`加载失败：${error.message}`); }
}

elements.config.addEventListener('submit', async event => {
  event.preventDefault(); notice('');
  try {
    const config = await fetch('/api/config', { method: 'PUT', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(values('config')) }).then(responseJSON);
    elements.testVoice.value = config.voice;
    controls.forEach(name => setControl('test', name, config[name]));
    notice('默认配置已保存，并已立即生效。', true);
  } catch (error) { notice(`保存失败：${error.message}`); }
});

elements.test.addEventListener('submit', async event => {
  event.preventDefault(); notice(''); elements.testButton.disabled = true; elements.testButton.textContent = '正在生成…';
  try {
    const payload = { text: id('test', 'text').value, ...values('test') };
    const response = await fetch('/api/tts', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(payload) });
    if (!response.ok) throw new Error((await response.json().catch(() => ({}))).error || `请求失败 (${response.status})`);
    const blob = await response.blob();
    if (audioURL) URL.revokeObjectURL(audioURL);
    audioURL = URL.createObjectURL(blob); elements.player.src = audioURL;
    await elements.player.play(); notice('试听音频已生成。', true);
  } catch (error) { notice(`试听失败：${error.message}`); }
  finally { elements.testButton.disabled = false; elements.testButton.textContent = '生成并播放'; }
});

bindControls('config'); bindControls('test'); initialize();
