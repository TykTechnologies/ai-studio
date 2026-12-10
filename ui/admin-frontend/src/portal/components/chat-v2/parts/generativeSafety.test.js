import { safeImageSrc, safeBackground, isExternalImage } from './generativeSafety';

describe('generativeSafety', () => {
  it('allows http(s), same-origin paths and inline images when the chat renders images', () => {
    const on = { renderImages: true };
    expect(safeImageSrc('https://example.com/a.png', on)).toBe('https://example.com/a.png');
    expect(safeImageSrc('http://example.com/a.png', on)).toBe('http://example.com/a.png');
    expect(safeImageSrc('/api/v1/branding/logo', on)).toBe('/api/v1/branding/logo');
    expect(safeImageSrc('data:image/png;base64,iVBORw0KGgo=', on)).toBe('data:image/png;base64,iVBORw0KGgo=');
  });

  // C-M7: with "Render images in responses" off (the default), nothing is
  // fetched from another origin.
  it('allows only same-origin paths and inline images when the chat does not render images', () => {
    expect(safeImageSrc('https://evil.example/a.png?d=secret')).toBeUndefined();
    expect(safeImageSrc('http://example.com/a.png', { renderImages: false })).toBeUndefined();
    expect(safeImageSrc('/api/v1/branding/logo')).toBe('/api/v1/branding/logo');
    expect(safeImageSrc(`${window.location.origin}/api/v1/branding/logo`)).toBe(`${window.location.origin}/api/v1/branding/logo`);
    expect(safeImageSrc('data:image/png;base64,iVBORw0KGgo=')).toBe('data:image/png;base64,iVBORw0KGgo=');
    expect(isExternalImage('https://evil.example/a.png')).toBe(true);
    expect(isExternalImage('javascript:alert(1)')).toBe(false);
  });

  it('rejects paths that the browser resolves to another origin', () => {
    for (const on of [false, true]) {
      expect(safeImageSrc('//evil.example/a.png', { renderImages: on })).toBeUndefined();
      expect(safeImageSrc('/\\evil.example/a.png', { renderImages: on })).toBeUndefined();
      expect(safeImageSrc('/\t/evil.example/a.png', { renderImages: on })).toBeUndefined();
    }
  });

  it('rejects script, protocol-relative and other schemes', () => {
    expect(safeImageSrc('javascript:alert(1)')).toBeUndefined();
    expect(safeImageSrc('JAVASCRIPT:alert(1)')).toBeUndefined();
    expect(safeImageSrc('data:text/html;base64,PHNjcmlwdD4=')).toBeUndefined();
    expect(safeImageSrc('//evil.example/a.png')).toBeUndefined();
    expect(safeImageSrc('file:///etc/passwd')).toBeUndefined();
    expect(safeImageSrc('')).toBeUndefined();
    expect(safeImageSrc(42)).toBeUndefined();
  });

  it('allows colours and gradients as backgrounds', () => {
    expect(safeBackground('#1f2430')).toBe('#1f2430');
    expect(safeBackground('rgba(0, 0, 0, 0.5)')).toBe('rgba(0, 0, 0, 0.5)');
    expect(safeBackground('linear-gradient(135deg, #23E2C2 0%, #5900CB 100%)')).toBe('linear-gradient(135deg, #23E2C2 0%, #5900CB 100%)');
  });

  it('rejects backgrounds that fetch or evaluate', () => {
    expect(safeBackground('url(https://evil.example/x.png)')).toBeUndefined();
    expect(safeBackground('url("javascript:alert(1)")')).toBeUndefined();
    expect(safeBackground('image-set("a.png" 1x)')).toBeUndefined();
    expect(safeBackground('expression(alert(1))')).toBeUndefined();
    expect(safeBackground('red; behavior: url(x)')).toBeUndefined();
    expect(safeBackground('a'.repeat(400))).toBeUndefined();
  });
});
