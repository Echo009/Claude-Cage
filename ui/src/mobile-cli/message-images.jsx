import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Image as Picture, ZoomIn, Maximize, X } from "lucide-react";
import { mobileText } from "./language.mjs";
import { useMedia } from "./transcript-media";

export function MessageImages({ sessionID, images, preview, onPreview, onDenied }) {
  if (!images?.length) return null;
  return <div className="message-images">
    {images.map((image, index) => <Thumbnail key={image} sessionID={sessionID} image={image}
      index={index} count={images.length} open={preview === image} onPreview={onPreview} onDenied={onDenied} />)}
  </div>;
}

function Thumbnail({ sessionID, image, index, count, open, onPreview, onDenied }) {
  const button = useRef(null);
  const [visible, setVisible] = useState(false);
  const [attempt, setAttempt] = useState(1);
  const { media, error, setError } = useMedia({ sessionID, image, thumbnail: true, onDenied, attempt: visible ? attempt : 0 });
  const label = mobileText("图片 {0} / {1}", index + 1, count);
  useEffect(() => {
    const observer = new IntersectionObserver(([entry]) => setVisible(entry.isIntersecting), { rootMargin: "200px" });
    observer.observe(button.current);
    return () => observer.disconnect();
  }, []);
  return <>
    <button type="button" className="message-image" ref={button} aria-haspopup="dialog"
      aria-label={error ? mobileText("重试") + " · " + label : label}
      onClick={() => error ? setAttempt(n => n + 1) : onPreview(image)}>
      {error ? <span role="status">{error}<br />{mobileText("重试")}</span> : media ?
        <img src={media} alt={label} onError={() => setError(mobileText("此设备无法解码该图片。"))} /> :
        <Picture size={20} aria-hidden="true" />}
    </button>
    {open && <ImageDialog sessionID={sessionID} image={image} label={label} trigger={button} onDenied={onDenied} />}
  </>;
}

function ImageDialog({ sessionID, image, label, trigger, onDenied }) {
  const dialog = useRef(null);
  const [attempt, setAttempt] = useState(1);
  const { media, error, progress, setError } = useMedia({ sessionID, image, attempt, onDenied });
  const [zoomed, setZoomed] = useState(false);
  const stage = useRef(null);
  const photo = useRef(null);
  const pointers = useRef(new Map());
  const view = useRef({ scale: 1, x: 0, y: 0 });

  // Keep the content point under the two fingers in place, clamping at
  // the actual image edges, including portrait screenshots in landscape.
  function transform(scale, dx = 0, dy = 0, center) {
    const area = stage.current, img = photo.current;
    if (!img) return;
    const prior = view.current;
    scale = Math.max(1, Math.min(6, scale));
    const ratio = scale / prior.scale;
    const rect = area.getBoundingClientRect();
    const axis = (value, delta, anchor, size, extent) => {
      const limit = Math.max(0, (size * scale - extent) / 2);
      return Math.min(limit, Math.max(-limit, value * ratio + delta + anchor * (1 - ratio)));
    };
    const x = axis(prior.x, dx, center ? center.x - rect.left - rect.width / 2 : 0, img.offsetWidth, rect.width);
    const y = axis(prior.y, dy, center ? center.y - rect.top - rect.height / 2 : 0, img.offsetHeight, rect.height);
    view.current = { scale, x, y };
    img.style.transform = `translate(${x}px, ${y}px) scale(${scale})`;
    setZoomed(scale > 1);
  }
  const point = e => ({ x: e.clientX, y: e.clientY });
  const move = event => {
    const touches = pointers.current;
    const prev = touches.get(event.pointerId);
    if (!prev) return;
    const next = point(event);
    touches.set(event.pointerId, next);
    const other = [...touches.values()].find(p => p !== next);
    const dx = next.x - prev.x, dy = next.y - prev.y;
    if (!other) return transform(view.current.scale, dx, dy);
    const distance = p => Math.hypot(p.x - other.x, p.y - other.y);
    const center = { x: (other.x + prev.x) / 2, y: (other.y + prev.y) / 2 };
    if (distance(prev)) transform(view.current.scale * distance(next) / distance(prev), dx / 2, dy / 2, center);
  };
  const up = event => pointers.current.delete(event.pointerId);
  useLayoutEffect(() => {
    const panel = dialog.current, source = trigger.current;
    panel.showModal();
    const observer = new ResizeObserver(() => transform(1));
    observer.observe(stage.current);
    return () => {
      observer.disconnect();
      panel.close();
      source?.focus({preventScroll:true});
    };
  }, [trigger]);

  return <dialog ref={dialog} className="message-image-dialog" aria-label={mobileText("查看图片")}
    onCancel={event => { event.preventDefault(); history.back(); }}>
    <div className="image-controls">
      <button type="button" className="action" onClick={() => history.back()}><X size={18} />{mobileText("关闭")}</button>
      <span>{label}</span>
      <button type="button" className="action" disabled={!media || !!error}
        onClick={() => transform(zoomed ? 1 : Math.max(2, photo.current.naturalWidth / photo.current.offsetWidth))}>
        {zoomed ? <Maximize size={17} /> : <ZoomIn size={17} />}{zoomed ? mobileText("全幅") : mobileText("放大阅读")}
      </button>
    </div>
    <div className="image-stage" ref={stage}
      onPointerDown={event => {
        if (!photo.current || pointers.current.size >= 2) return;
        event.currentTarget.setPointerCapture(event.pointerId);
        pointers.current.set(event.pointerId, point(event));
      }} onPointerMove={move} onPointerUp={up} onPointerCancel={up} onLostPointerCapture={up}>
      {error ? <div role="alert"><p>{error}</p><button className="action" type="button" onClick={() => setAttempt(n => n + 1)}>{mobileText("重试")}</button></div>
        : media ? <img ref={photo} src={media} alt={label} draggable={false} onError={() => setError(mobileText("此设备无法解码该图片。"))} />
          : <span role="status">{progress}%</span>}
    </div>
  </dialog>;
}
