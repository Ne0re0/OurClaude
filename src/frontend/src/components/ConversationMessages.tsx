type DisplayMessage = { role: string; text: string; images: string[] }

function object(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown> : null
}

function imageURL(part: Record<string, unknown>): string | null {
  const source = object(part.source)
  if (source?.type === 'base64' && typeof source.data === 'string' &&
      typeof source.media_type === 'string' && /^(image\/png|image\/jpeg|image\/webp|image\/gif)$/.test(source.media_type)) {
    return `data:${source.media_type};base64,${source.data}`
  }
  const image = object(part.image_url)
  const url = typeof part.image_url === 'string' ? part.image_url : image?.url
  if (typeof url !== 'string') return null
  if (/^https:\/\//i.test(url) || /^data:image\/(png|jpeg|webp|gif);base64,/i.test(url)) return url
  return null
}

function contentParts(content: unknown): { text: string; images: string[] } {
  if (typeof content === 'string') return { text: content, images: [] }
  if (!Array.isArray(content)) return { text: '', images: [] }
  const text: string[] = []
  const images: string[] = []
  for (const value of content) {
    if (typeof value === 'string') { text.push(value); continue }
    const part = object(value)
    if (!part) continue
    if (typeof part.text === 'string') text.push(part.text)
    if (part.type === 'tool_use' && typeof part.name === 'string') text.push(`Tool call: ${part.name}`)
    const image = imageURL(part)
    if (image) images.push(image)
    else if (part.type === 'input_image' && typeof part.file_id === 'string') text.push('Image attached (file preview unavailable)')
  }
  return { text: text.filter(s => s.trim()).join('\n'), images }
}

function displayMessages(input: unknown): DisplayMessage[] {
  if (typeof input === 'string') return input.trim() ? [{ role: 'user', text: input, images: [] }] : []
  if (!Array.isArray(input)) return []
  const result: DisplayMessage[] = []
  for (const value of input) {
    const message = object(value)
    if (!message || typeof message.role !== 'string') continue
    const { text, images } = contentParts(message.content)
    if (text.trim() || images.length) result.push({ role: message.role, text, images })
  }
  return result
}

export default function ConversationMessages({ messages, response }: { messages: unknown; response: string }) {
  const visible = displayMessages(messages)
  if (response?.trim()) visible.push({ role: 'assistant', text: response, images: [] })
  if (!visible.length) return <div className="text-center text-gray-400 dark:text-gray-500 py-12">No visible conversation content was captured.</div>
  return <>
    {visible.map((msg, i) => <div key={i} className={`flex ${msg.role === 'user' ? 'justify-end' : 'justify-start'}`}>
      <div className={`max-w-[85%] rounded-2xl px-4 py-3 text-sm whitespace-pre-wrap break-words ${msg.role === 'user'
        ? 'bg-brand-500 text-white rounded-br-sm'
        : 'bg-gray-100 dark:bg-gray-800 text-gray-800 dark:text-gray-200 rounded-bl-sm'}`}>
        <div className="text-xs font-medium mb-1 opacity-60 uppercase tracking-wide">{msg.role}</div>
        {msg.text && <div>{msg.text}</div>}
        {msg.images.map((src, j) => <a key={j} href={src} target="_blank" rel="noopener noreferrer" className="block mt-2">
          <img src={src} alt="Attached image" loading="lazy" className="max-h-96 max-w-full rounded-lg object-contain" />
        </a>)}
      </div>
    </div>)}
  </>
}
