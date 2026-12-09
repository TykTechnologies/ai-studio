---
section: security
group: Chat
---
- **Generative UI cards follow "Render images in responses"** (TAS-90). With the setting off (the default), an image in a generative UI card, whether an Image component or an image in the card's Markdown, is shown as a link the browser never loads, as images in chat messages already were. Before, cards loaded any http(s) image the model named, so a prompt injection could send data to another host. Images from AI Studio itself and inline images still show. See [Chat interface](docs/site/docs/chat-interface.md).
