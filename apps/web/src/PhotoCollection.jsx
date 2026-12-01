import React, { useEffect, useRef, useState } from "react";
import { Icon } from "./Interface.jsx";
import { ScreeningControls } from "./ScreeningControls.jsx";

const pictures = [
  { id: "highlands", title: "群山之间", caption: "最后一束暖光，沿着山脊缓缓落下。", detail: "山岳", focal: "68% 40%", alt: "晚霞映照下的金色山峰与幽暗山谷" },
  { id: "coast", title: "潮汐来信", caption: "白浪在深蓝海岸留下一道道细线。", detail: "海岸", focal: "51% 55%", alt: "白色海浪拍打深蓝色海岸旁的岩石" },
  { id: "city", title: "城市入夜", caption: "雨后的街道，收藏着霓虹的倒影。", detail: "城市", focal: "64% 50%", alt: "雨后蓝调街景与霓虹灯光" },
  { id: "dunes", title: "沙丘的轮廓", caption: "风穿过沙海，光影勾勒出柔软的棱线。", detail: "荒漠", focal: "64% 47%", alt: "夕阳照亮起伏的橙色沙丘" }
].map(picture => ({ ...picture, cover: `/media/${picture.id}.webp` }));

export function PhotoCollection() {
  const [index, setIndex] = useState(0);
  const [playing, setPlaying] = useState(false);
  const [lineupOpen, setLineupOpen] = useState(false);
  const surface = useRef(null);
  const start = useRef(null);
  const lastWheel = useRef(null);
  const current = pictures[index];

  useEffect(() => {
    if (!playing || lineupOpen) return;
    const timer = window.setTimeout(() => setIndex(value => (value + 1) % pictures.length), 5000);
    return () => window.clearTimeout(timer);
  }, [playing, lineupOpen, index]);

  useEffect(() => {
    const pauseWhenHidden = () => { if (document.hidden) setPlaying(false); };
    document.addEventListener("visibilitychange", pauseWhenHidden);
    return () => document.removeEventListener("visibilitychange", pauseWhenHidden);
  }, []);

  useEffect(() => {
    const stage = surface.current;
    function step(direction) {
      setIndex(value => Math.max(0, Math.min(value + direction, pictures.length - 1)));
    }
    function onWheel(event) {
      if (event.ctrlKey || event.metaKey || event.shiftKey || !event.cancelable || Math.abs(event.deltaY) <= Math.abs(event.deltaX)) return;
      event.preventDefault();
      const now = performance.now();
      const direction = Math.sign(event.deltaY);
      const last = lastWheel.current;
      lastWheel.current = { time: now, direction };
      if (!last || last.direction !== direction || now - last.time >= 180) step(direction);
    }
    function onKey(event) {
      if (event.defaultPrevented || event.isComposing || event.repeat || event.ctrlKey || event.altKey || event.metaKey ||
          document.querySelector("dialog[open], .account-menu[open]") || event.target?.closest?.("input, textarea, select, [contenteditable]")) return;
      const key = event.key.toLowerCase();
      if (["arrowdown", "arrowright", "j", "arrowup", "arrowleft", "k"].includes(key)) {
        event.preventDefault();
        step(["arrowdown", "arrowright", "j"].includes(key) ? 1 : -1);
      } else if (key === " " && !event.target?.closest?.("a, button, summary")) {
        event.preventDefault();
        setPlaying(value => !value);
      }
    }
    stage.addEventListener("wheel", onWheel, { passive: false });
    window.addEventListener("keydown", onKey);
    return () => {
      stage.removeEventListener("wheel", onWheel);
      window.removeEventListener("keydown", onKey);
    };
  }, []);

  function startSwipe(event) {
    if (!event.isPrimary || event.button !== 0 || event.target.closest("button, a, dialog")) return;
    start.current = { id: event.pointerId, x: event.clientX, y: event.clientY };
    event.currentTarget.setPointerCapture(event.pointerId);
  }

  function finishSwipe(event) {
    const origin = start.current;
    start.current = null;
    if (!origin || origin.id !== event.pointerId) return;
    const distance = event.clientY - origin.y;
    if (Math.abs(distance) < 44 || Math.abs(distance) <= Math.abs(event.clientX - origin.x)) return;
    setIndex(value => Math.max(0, Math.min(value + (distance < 0 ? 1 : -1), pictures.length - 1)));
  }

  return (
    <section className="photo-hero" aria-label="本地风景影集" ref={surface}
      onPointerDown={startSwipe} onPointerUp={finishSwipe} onPointerCancel={() => { start.current = null; }}>
      <div className="gallery-images">
        {pictures.map((picture, position) => (
          <img key={picture.id} src={picture.cover} className={`hero-photo${position === index ? " selected" : ""}`}
            alt={position === index ? picture.alt : ""} draggable={false} fetchpriority={position === 0 ? "high" : "low"}
            style={{ objectPosition: picture.focal }} />
        ))}
      </div>
      <div className="hero-shade" />
      <div className="hero-copy">
        <div className="gallery-credit"><Icon name="layers" /><span>本地风景影集</span><i />{current.detail}</div>
        <div aria-live={playing ? "off" : "polite"} aria-atomic="true">
          <div className="hero-title-group" key={current.id}>
            <h2>{current.title}</h2>
            <p>{current.caption}</p>
          </div>
        </div>
        <button type="button" className="hero-play" aria-pressed={playing} onClick={() => setPlaying(value => !value)}>
          <Icon name={playing ? "pause" : "play_arrow"} />{playing ? "暂停放映" : "播放影集"}
        </button>
      </div>
      <div className="gallery-timeline" aria-hidden="true">
        {pictures.map((picture, position) => <span key={picture.id} className={position === index ? "current" : ""} />)}
      </div>
      <ScreeningControls entries={pictures} index={index} gallery onSelect={setIndex} onOpenChange={setLineupOpen} />
    </section>
  );
}
