import React from "react";

const paths = {
  explore: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20Zm4.5-14.5-2.9 6.1-6.1 2.9 2.9-6.1 6.1-2.9Z",
  auto_awesome: "m12 3 2.2 6.8L21 12l-6.8 2.2L12 21l-2.2-6.8L3 12l6.8-2.2L12 3Zm7-1v4m-2-2h4",
  local_fire_department: "M12.2 2c.4 4-4.9 5.1-3.5 10.4-1.8-.6-2.6-2.4-2.7-4.1C1 14 4.5 22 12 22c7.9 0 11.4-9 5.4-14.5.2 2-1.1 3.7-2.1 4.2.5-4.1-.8-7.2-3.1-9.7Z",
  subscriptions: "M3 8.5h18v12H3Zm3-4h12M9 1h6m-5 11 4 2.5-4 2.5Z",
  notifications: "M18 8a6 6 0 0 0-12 0c0 7-3 7.5-3 9h18c0-1.5-3-2-3-9ZM10 20a2.2 2.2 0 0 0 4 0",
  person: "M16 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0ZM4 21v-1a8 7 0 0 1 16 0v1",
  home: "m3 10 9-7 9 7v11h-7v-7h-4v7H3Z",
  keyboard: "M4 5h16a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Zm3 5h.01M10 10h.01M14 10h.01M17 10h.01M8 15h8",
  chevron_right: "m9 5 7 7-7 7", chevron_left: "m15 5-7 7 7 7",
  arrow_back: "M20 12H4m7-7-7 7 7 7",
  expand_more: "m5 9 7 7 7-7", plus: "M12 5v14M5 12h14",
  close: "m6 6 12 12M18 6 6 18", refresh: "M20 10a8 8 0 1 0-.7 7M20 4v6h-6",
  lock: "M5 10h14v11H5Zm3 0V6a4 4 0 0 1 8 0v4m-4 5v2",
  movie: "M3 9h18v11H3Zm0 0L2 5l18-4 1 4L3 9Zm5-5 3 3m3-4 3 3",
  image: "M3 3h18v18H3Zm0 14 5-5 4 4 3-3 6 6M16 7a1.5 1.5 0 1 0 0 3 1.5 1.5 0 0 0 0-3Z",
  layers: "m12 3 9 5-9 5-9-5 9-5ZM3 12l9 5 9-5M3 16l9 5 9-5",
  video_library: "M6 3h14v13M3 7h13v14H3Zm5 4 4 3-4 3Z",
  play_arrow: "m7 4 13 8-13 8Z", pause: "M7 5h3v14H7Zm7 0h3v14h-3Z",
  favorite: "M20.8 4.9a5.2 5.2 0 0 0-7.4 0L12 6.3l-1.4-1.4a5.2 5.2 0 0 0-7.4 7.4L12 21l8.8-8.7a5.2 5.2 0 0 0 0-7.4Z",
  bookmark: "M6 3h12v18l-6-4-6 4Z", chat_bubble: "M21 11a9 8 0 0 1-9 8 11 11 0 0 1-4-.7L3 21l1.4-5A7.5 7.5 0 0 1 3 11a9 8 0 0 1 18 0Z",
  volume_up: "M3 9h4l5-5v16l-5-5H3Zm12 0a4 4 0 0 1 0 6m3-9a8 8 0 0 1 0 12",
  volume_off: "M3 9h4l5-5v16l-5-5H3Zm13 0 5 6m0-6-5 6",
  send: "m3 3 19 9-19 9 3-9-3-9Zm3 9h16", person_add: "M14 7a4 4 0 1 1-8 0 4 4 0 0 1 8 0ZM2 20a8 7 0 0 1 14-4m3-5v7m-3.5-3.5h7",
  visibility: "M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Zm13 0a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z",
  visibility_off: "m3 3 18 18M9 5.5c6-2 11 3 13 6.5a18 18 0 0 1-3 4M6.3 7A19 19 0 0 0 2 12s4 7 10 7c2 0 3.3-.4 4.9-1.2",
  logout: "M10 3H4v18h6m-1-9h12m-5-5 5 5-5 5", login: "M14 3h6v18h-6m-12-9h13m-5-5 5 5-5 5",
  upload: "M12 15V3m-5 5 5-5 5 5M4 15v5h16v-5",
  edit: "m4 15 12-12 5 5L9 20l-6 1 1-6Zm10-10 5 5",
  done_all: "m2 12 5 5L19 5m-7 11 2 2 9-10",
  campaign: "m3 9 17-5v16L3 15Zm4 7 2 5h4l-2-4", info: "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Zm-10 0v5m0-10v.1",
  hourglass_top: "M5 3h14m-14 18h14M7 3c0 5 1 7 5 9-4 2-5 4-5 9m10-18c0 5-1 7-5 9 4 2 5 4 5 9",
  sync_problem: "M20 10a8 8 0 1 0-.7 7M20 4v6h-6M12 9v4m0 3h.01",
};

const aliases = { manage_accounts: "edit", publish: "upload", replay: "refresh" };

export function Icon({ name, className = "" }) {
  return (
    <svg className={`icon ${className}`} viewBox="0 0 24 24" fill="none" stroke="currentColor"
      strokeWidth="1.65" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
      <path d={paths[name] || paths[aliases[name]] || paths.info} />
    </svg>
  );
}

export function FallbackImage({ src, fallback, ...props }) {
  return <img {...props} src={src || fallback} onError={event => {
    const element = event.currentTarget;
    if (element.getAttribute("src") !== fallback) element.src = fallback;
  }} />;
}

export function Brand() {
  return (
    <span className="brand">
      <img className="brand-mark" width="33" height="33" src="/favicon.svg" alt="" />
      <span>GCFeed</span>
    </span>
  );
}
