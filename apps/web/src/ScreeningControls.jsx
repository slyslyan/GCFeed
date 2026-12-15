import React, { useEffect, useRef, useState } from "react";
import { FallbackImage, Icon } from "./Interface.jsx";

export function ScreeningControls({ entries, index, onSelect, gallery = false, disabled = false,
  onOpenChange, loadingMore = false, pageError = false, onRetry, restartHot = false }) {
  const [open, setOpen] = useState(false);
  const dialog = useRef(null);
  const trigger = useRef(null);
  const label = gallery ? "影集选片" : "频道片单";

  useEffect(() => {
    if (!open) return;
    const element = dialog.current;
    element.showModal();
    element.querySelector('[aria-current="true"]')?.focus();
    return () => {
      element.close();
      trigger.current?.focus({ preventScroll: true });
    };
  }, [open]);

  function changeOpen(value, changingItem = false) {
    setOpen(value);
    onOpenChange?.(value, changingItem);
  }

  function moveFocus(event) {
    const key = event.key;
    if (!["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End"].includes(key)) return;
    const columns = getComputedStyle(event.currentTarget).gridTemplateColumns.split(" ").length;
    const step = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -columns, ArrowDown: columns }[key];
    const buttons = Array.from(event.currentTarget.querySelectorAll(".lineup-card"));
    const focused = buttons.indexOf(document.activeElement);
    if (focused < 0) return;
    event.preventDefault();
    const next = key === "Home" ? 0 : key === "End" ? buttons.length - 1 : focused + step;
    buttons[next]?.focus();
  }

  return (
    <>
      <button type="button" className="lineup-trigger" aria-label={label} aria-haspopup="dialog" aria-expanded={open}
        ref={trigger} aria-disabled={disabled || undefined} onClick={() => { if (!disabled) changeOpen(true); }}>
        <Icon name="video_library" /><span>{label}</span>
        <small>{String(index + 1).padStart(2, "0")} <i>/</i> {String(entries.length).padStart(2, "0")}</small>
      </button>
      {(entries.length > 1 || restartHot) && <div className="feed-pager" aria-label="切换作品">
        <button type="button" disabled={disabled || index === 0} onClick={() => onSelect(index - 1)}
          aria-label={gallery ? "上一幅" : "上一条视频"}><Icon name="expand_more" className="point-up" /></button>
        <button type="button" disabled={disabled || (index === entries.length - 1 && !restartHot)} onClick={() => onSelect(index + 1)}
          aria-label={restartHot ? "重新加载热榜" : gallery ? "下一幅" : "下一条视频"}><Icon name={restartHot ? "refresh" : "expand_more"} /></button>
      </div>}
      {open && <dialog ref={dialog} className="lineup-dialog" aria-label={label}
        onCancel={event => { event.preventDefault(); changeOpen(false); }}
        onClick={event => {
          if (event.target !== event.currentTarget) return;
          const r = event.currentTarget.getBoundingClientRect();
          if (event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom) changeOpen(false);
        }}>
        <header>
          <h2>{label}</h2>
          <button type="button" className="circle-control" aria-label="关闭片单" onClick={() => changeOpen(false)}><Icon name="close" /></button>
        </header>
        <div className="lineup-grid" onKeyDown={moveFocus}>
          {entries.map((entry, position) => (
            <button type="button" key={entry.id} className="lineup-card" aria-current={position === index ? "true" : undefined}
              onClick={() => { changeOpen(false, position !== index); onSelect(position); }}>
              <span className="lineup-frame"><FallbackImage src={entry.cover} fallback="/media/cover.svg" alt="" loading="lazy" /></span>
              <span className="lineup-copy"><strong>{entry.title}</strong><small>{entry.detail}</small></span>
            </button>
          ))}
        </div>
        {loadingMore && <p role="status">正在加载更多视频…</p>}
        {pageError && <p role="status">更多视频加载失败 <button type="button" onClick={onRetry}>重试</button></p>}
      </dialog>}
    </>
  );
}
