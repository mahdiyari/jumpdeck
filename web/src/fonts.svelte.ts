import { prefs } from './state.svelte'
import jetbrains from './fonts/jetbrainsmono.woff2'
import fira from './fonts/firacode.woff2'
import cascadia from './fonts/cascadiacode.woff2'
import source from './fonts/sourcecodepro.woff2'
import hack from './fonts/hack.woff2'
import iosevka from './fonts/iosevka.woff2'
import meslo from './fonts/meslo.woff2'
import maple from './fonts/maplemono.woff2'
import plex from './fonts/ibmplexmono.woff2'
import proto from './fonts/0xproto.woff2'
import neon from './fonts/monaspaceneon.woff2'
import geist from './fonts/geistmono.woff2'

// Only URLs go into the JS bundle. Keep the old patched stacks for saved preferences.
function preset(label: string, url: string, weight: string, patched?: string) {
  return { label, url, weight, value: `"${label}", monospace`, patched }
}
export const fonts = [
  preset('JetBrains Mono', jetbrains, '100 800', '"JetBrainsMono Nerd Font", "JetBrainsMono NF", monospace'),
  preset('Fira Code', fira, '300 700', '"FiraCode Nerd Font", "FiraCode NF", monospace'),
  preset('Cascadia Code', cascadia, '200 700', '"CaskaydiaCove Nerd Font", "CaskaydiaCove NF", monospace'),
  preset('Source Code Pro', source, '200 900'),
  preset('Hack', hack, '400', '"Hack Nerd Font", "Hack NF", monospace'),
  preset('Iosevka', iosevka, '400'),
  preset('Meslo LG S', meslo, '400', '"MesloLGS NF", "MesloLGS Nerd Font", monospace'),
  preset('Maple Mono', maple, '100 800'),
  preset('IBM Plex Mono', plex, '400'),
  preset('0xProto', proto, '400'),
  preset('Monaspace Neon', neon, '400'),
  preset('Geist Mono', geist, '100 900'),
]
export const selectedFont = (family: string) => fonts.find(f => f.value === family || f.patched === family)
export const systemFont = 'ui-monospace, "Cascadia Mono", "JetBrains Mono", "SF Mono", Menlo, Consolas, "DejaVu Sans Mono", "Liberation Mono", monospace'
export const terminalFont = $state({ family: systemFont, status: '' })

// A CSS font check also succeeds for nonexistent families. Probe local faces explicitly.
async function load(font: typeof fonts[number], family: string) {
  const { label, url, weight } = font
  const names = family === font.patched ? family.split(', ').slice(0, -1) : []
  names.push(`"${label}"`, `"${label} Regular"`, `"${label.replaceAll(' ', '')}-Regular"`)
  const local = new FontFace('JumpdeckProbe', names.map(n => `local(${n})`).join(', '))
  if (await local.load().catch(() => null)) {
    const stack = family === font.patched ? family.replace('monospace', font.value) : family
    return { family: stack, status: 'Using a local font.' }
  }
  const alias = `"Jumpdeck ${label}"`
  const face = await new FontFace(alias, `url("${url}")`, { weight }).load()
  document.fonts.add(face)
  return { family: `${alias}, monospace`, status: 'Loaded from Jumpdeck.' }
}

const loads = new Map<string, Promise<typeof terminalFont>>()
$effect.root(() => {
  $effect(() => {
    const family = prefs.fontFamily
    const font = selectedFont(family)
    if (!font) {
      terminalFont.family = family
      terminalFont.status = family === systemFont ? 'Using system monospace.' : 'Custom fonts must be installed on this device.'
      return
    }
    // Keep the previous face until the new one is ready so xterm measures it only once.
    terminalFont.status = 'Loading font…'
    const pending = loads.get(family) ?? load(font, family)
    loads.set(family, pending)
    pending.then(result => {
      if (prefs.fontFamily === family) Object.assign(terminalFont, result)
    }, () => {
      loads.delete(family)
      if (prefs.fontFamily !== family) return
      terminalFont.family = systemFont
      terminalFont.status = `Could not load ${font.label}. Using system monospace.`
    })
  })
})
