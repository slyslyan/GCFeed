import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { Brand, Icon, FallbackImage } from "./Interface.jsx";
import { PhotoCollection } from "./PhotoCollection.jsx";
import { ScreeningControls } from "./ScreeningControls.jsx";

const TOKEN_KEY = "gcfeed.accessToken";
const USER_KEY = "gcfeed.user";
const DEVICE_KEY = "gcfeed.deviceID";
const PUBLIC_PROFILE_KEY = "gcfeed.publicProfiles";
const FEED_TRANSITION_MS = 320;
const DEFAULT_PLAYBACK_CONFIG = {
  platform: "Web",
  network_type: "DEFAULT",
  preload_count: 3,
  buffer_ms: 1200
};
const FEED_SCENES = [
  { key: "timeline", label: "发现", route: "/timeline", icon: "explore" },
  { key: "recommend", label: "为你推荐", route: "/recommend", icon: "auto_awesome" },
  { key: "following", label: "正在关注", route: "/following", icon: "subscriptions" },
  { key: "hot", label: "热门榜单", route: "/hotfeed", icon: "local_fire_department" }
];

const image = {
  currentUser: "/media/avatar.svg",
  stage: "/media/cover.svg"
};

const emptyProfile = {
  id: 0,
  account: "",
  nickname: "",
  avatar_url: image.currentUser,
  bio: "",
  role: "",
  status: 0
};

function App() {
  const [route, setRoute] = useState(() => normalizeRoute(window.location.pathname));
  const [token, setToken] = useState(() => localStorage.getItem(TOKEN_KEY) || "");
  const [user, setUser] = useState(() => readStoredUser());
  const [unreadCount, setUnreadCount] = useState(0);

  // apiRequest 是无状态模块函数,这里注册刷新成功后的回调:回写 token 状态与 localStorage。
  useEffect(() => {
    registerSessionRefreshHandler((nextToken) => {
      setToken(nextToken);
      localStorage.setItem(TOKEN_KEY, nextToken);
    });
    return () => registerSessionRefreshHandler(null);
  }, []);

  useEffect(() => {
    const handlePopState = () => setRoute(normalizeRoute(window.location.pathname));
    window.addEventListener("popstate", handlePopState);
    return () => window.removeEventListener("popstate", handlePopState);
  }, []);

  useEffect(() => {
    if (route === "/") {
      navigate(token ? "/recommend" : "/timeline", setRoute, true);
    }
    if ((route === "/profile" || route === "/messages") && !(token && user)) {
      navigate("/auth", setRoute, true);
    }
  }, [route, token, user]);

  const refreshUnreadCount = useCallback(() => {
    if (!token || !user) {
      setUnreadCount(0);
      return Promise.resolve(0);
    }
    return apiRequest("/api/message-stats/unread", { token })
      .then((data) => {
        const count = Number(data.unread_count || 0);
        setUnreadCount(Number.isFinite(count) ? count : 0);
        return count;
      })
      .catch((error) => {
        if (error.status === 401) {
          setUnreadCount(0);
        }
        return 0;
      });
  }, [token, user]);

  useEffect(() => {
    refreshUnreadCount();
  }, [refreshUnreadCount, route]);

  const session = useMemo(
    () => ({
      token,
      user,
      setAuth(nextToken, nextUser) {
        setToken(nextToken);
        setUser(nextUser);
        if (nextToken) {
          localStorage.setItem(TOKEN_KEY, nextToken);
        } else {
          localStorage.removeItem(TOKEN_KEY);
        }
        localStorage.setItem(USER_KEY, JSON.stringify(nextUser));
      },
      clearAuth() {
        setToken("");
        setUser(null);
        localStorage.removeItem(TOKEN_KEY);
        localStorage.removeItem(USER_KEY);
      }
    }),
    [token, user]
  );

  const onNavigate = useCallback(path => navigate(path, setRoute), []);
  if (route === "/auth" || ((route === "/profile" || route === "/messages") && !(token && user))) return <LoginPage session={session} onNavigate={onNavigate} />;

  const userID = publicUserIDFromRoute(route);
  let page;
  if (route === "/profile") page = <ProfilePage session={session} onNavigate={onNavigate} />;
  else if (userID > 0) page = <PublicProfilePage key={userID} userID={userID} onNavigate={onNavigate} />;
  else if (route === "/upload") page = <UploadPage session={session} onNavigate={onNavigate} />;
  else if (route === "/messages") page = <MessagesPage session={session} onNavigate={onNavigate} onUnreadChange={refreshUnreadCount} unreadCount={unreadCount} />;
  else {
    const scene = feedSceneFromRoute(route === "/" && token ? "/recommend" : route);
    page = <FeedPage key={scene} feedScene={scene} session={session} onNavigate={onNavigate} />;
  }
  return <AppShell user={user} route={route} authenticated={Boolean(token && user)} unreadCount={unreadCount} onNavigate={onNavigate} onLogout={() => logout(session, setRoute)}>{page}</AppShell>;
}

function LoginPage({ session, onNavigate }) {
  const [mode, setMode] = useState("login");
  const [form, setForm] = useState({ account: "", password: "", nickname: "" });
  const [showPassword, setShowPassword] = useState(false);
  const [message, setMessage] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const registering = mode === "register";

  useEffect(() => {
    document.title = `${registering ? "创建账号" : "登录"} · GCFeed`;
  }, [registering]);

  async function handleSubmit(event) {
    event.preventDefault();
    if (submitting) return;
    setSubmitting(true);
    setMessage("");
    let created = false;
    try {
      if (registering) {
        await apiRequest("/api/users", {
          method: "POST",
          body: { account: form.account.trim(), password: form.password, nickname: form.nickname.trim() }
        });
        created = true;
      }
      const { access_token: accessToken } = await apiRequest("/api/sessions", {
        method: "POST",
        body: { account: form.account.trim(), password: form.password }
      });
      const profile = await apiRequest("/api/users/me", { token: accessToken });
      session.setAuth(accessToken, profile);
      onNavigate("/recommend");
    } catch (error) {
      if (created) setMode("login");
      setMessage(created ? "账号已创建，请重新登录。" : error.message || (registering ? "注册失败，请再试一次。" : "登录失败，请检查账号和密码。"));
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <main className="auth-page">
      <header className="auth-header">
        <Brand />
        <button className="auth-back" type="button" onClick={() => onNavigate("/timeline")}>
          <Icon name="arrow_back" /> 返回发现
        </button>
      </header>
      <div className="auth-art" aria-hidden="true">
        <img src="/media/highlands.webp" alt="" />
      </div>
      <section className="auth-content" aria-labelledby="auth-title">
        <div className="auth-form-card">
          <h1 id="auth-title">{registering ? "创建账号" : "登录 GCFeed"}</h1>
          <div className="auth-mode-switch" role="group" aria-label="账号操作">
            {["login", "register"].map((tab) => (
              <button type="button" key={tab} aria-pressed={mode === tab} disabled={submitting}
                onClick={() => {
                  setMode(tab);
                  setMessage("");
                  setShowPassword(false);
                }}>{tab === "login" ? "登录" : "注册"}</button>
            ))}
          </div>
          <form className="account-form" onSubmit={handleSubmit}>
            <label className="field-label">
              <span>用户名</span>
              <input value={form.account} autoComplete="username" autoCapitalize="none" spellCheck={false} required
                placeholder="输入用户名" onChange={(event) => setForm({ ...form, account: event.target.value })} />
            </label>
            {registering && (
              <label className="field-label">
                <span>昵称</span>
                <input value={form.nickname} autoComplete="nickname" required placeholder="希望大家怎么称呼你"
                  onChange={(event) => setForm({ ...form, nickname: event.target.value })} />
              </label>
            )}
            <div className="field-label">
              <label htmlFor="auth-password">密码</label>
              <div className="auth-password-wrap">
                <input id="auth-password" type={showPassword ? "text" : "password"}
                  autoComplete={registering ? "new-password" : "current-password"} value={form.password} required
                  placeholder="输入密码" onChange={(event) => setForm({ ...form, password: event.target.value })} />
                <button type="button" aria-label={showPassword ? "隐藏密码" : "显示密码"} aria-pressed={showPassword}
                  onClick={() => setShowPassword((value) => !value)}>
                  <Icon name={showPassword ? "visibility_off" : "visibility"} />
                </button>
              </div>
            </div>
            {message && <p className="form-message" role="alert">{message}</p>}
            <button className="page-primary" type="submit" disabled={submitting}>
              {submitting ? "提交中…" : registering ? "注册并登录" : "登录账号"}
            </button>
          </form>
        </div>
      </section>
    </main>
  );
}

function AppShell({ children, user, route, authenticated, unreadCount, onNavigate, onLogout }) {
  const shortcuts = useRef(null);
  const account = useRef(null);
  const scene = FEED_SCENES.find(item => item.route === route);
  const immersive = Boolean(scene || route === "/");
  const title = scene?.label || ({ "/upload": "发布视频", "/messages": "消息中心", "/profile": "个人主页" }[route]) || "创作者主页";
  const messagesLink = { label: "消息中心", route: "/messages", icon: "notifications" };

  useEffect(() => {
    document.title = `${title} · GCFeed`;
    const themeColor = document.querySelector('meta[name="theme-color"]');
    const baseColor = themeColor?.content;
    if (themeColor && immersive) themeColor.content = "#151715";
    window.scrollTo(0, 0);
    if (account.current) account.current.open = false;
    const closeAccount = event => {
      if (!account.current?.contains(event.target)) account.current?.removeAttribute("open");
    };
    const closeOnEscape = event => {
      if (event.key === "Escape" && account.current?.open) {
        account.current.open = false;
        account.current.querySelector("summary")?.focus();
      }
    };
    document.addEventListener("pointerdown", closeAccount);
    document.addEventListener("keydown", closeOnEscape);
    return () => {
      if (themeColor) themeColor.content = baseColor;
      document.removeEventListener("pointerdown", closeAccount);
      document.removeEventListener("keydown", closeOnEscape);
    };
  }, [immersive, route, title]);

  function renderLink(item) {
    const active = route === item.route;
    return <a key={item.route} href={item.route} className={`nav-link${active ? " active" : ""}`}
      aria-current={active ? "page" : undefined} onClick={event => {
        if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        onNavigate(!authenticated && item.route === "/messages" ? "/auth" : item.route);
      }}>
      <Icon name={item.icon} /><span>{item.label}</span>
      {item.route === "/messages" && unreadCount > 0 && <small className="nav-badge">{formatBadgeCount(unreadCount)}</small>}
    </a>;
  }

  return <div className={`app-shell${immersive ? " is-immersive" : ""}`}>
    <header className="top-nav">
      <div className="masthead">
        <button type="button" className="brand-home" aria-label="GCFeed 首页" onClick={() => onNavigate(authenticated ? "/recommend" : "/timeline")}><Brand /></button>
        <nav className="channel-navigation" aria-label="主导航">{FEED_SCENES.map(renderLink)}</nav>
        <div className="top-actions">
          <button type="button" className="header-tool shortcut-trigger" aria-label="快捷键" title="快捷键"
            onClick={() => shortcuts.current.showModal()}><Icon name="keyboard" /></button>
          <a className="header-tool inbox-link" href={authenticated ? "/messages" : "/auth"}
            aria-label={unreadCount > 0 ? `消息中心，${unreadCount} 条未读` : "消息中心"} title="消息中心"
            aria-current={route === "/messages" ? "page" : undefined} onClick={event => {
              if (event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
              event.preventDefault();
              onNavigate(authenticated ? "/messages" : "/auth");
            }}>
            <Icon name="notifications" />{unreadCount > 0 && <span className="unread-dot" />}
          </a>
          <button type="button" className="upload-button" onClick={() => onNavigate(authenticated ? "/upload" : "/auth")}>
            <Icon name="plus" />发布视频
          </button>
          {authenticated ? <details className="account-menu" ref={account}>
            <summary aria-label="账户菜单"><FallbackImage fallback={image.currentUser} src={user.avatar_url} alt="" /><Icon name="expand_more" /></summary>
            <div>
              <strong>{user.nickname || user.account}</strong>
              <button onClick={() => onNavigate("/profile")}><Icon name="person" />个人主页</button>
              <button onClick={onLogout}><Icon name="logout" />退出登录</button>
            </div>
          </details> : <button type="button" className="login-button" onClick={() => onNavigate("/auth")}>登录</button>}
        </div>
      </div>
    </header>
    <div className="main-column">{children}</div>
    <nav className="mobile-navigation" aria-label="底部导航">{[...FEED_SCENES, messagesLink].map(renderLink)}</nav>
    <dialog className="shortcut-dialog" ref={shortcuts} aria-labelledby="shortcut-title" onClick={event => { if (event.target === shortcuts.current) shortcuts.current.close(); }}>
      <div><header><h2 id="shortcut-title">播放器快捷键</h2><button type="button" className="circle-control" aria-label="关闭快捷键" onClick={() => shortcuts.current.close()}><Icon name="close" /></button></header>
        <dl>{[["上一条", "↑ / K"], ["下一条", "↓ / J"], ["播放或暂停", "Space"], ["点赞", "L"], ["收藏", "F"], ["关注作者", "R"], ["打开评论", "C"]].map(([label, key]) => <div key={key}><dt>{label}</dt><dd><kbd>{key}</kbd></dd></div>)}</dl>
      </div>
    </dialog>
  </div>;
}

function FeedPage({ feedScene, session, onNavigate }) {
  const [items, setItems] = useState([]);
  const [index, setIndex] = useState(0);
  const [liked, setLiked] = useState({});
  const [favorited, setFavorited] = useState({});
  const [following, setFollowing] = useState({});
  const [interactions, setInteractions] = useState({});
  const pendingInteractions = useRef(new Set());
  const [commentsOpen, setCommentsOpen] = useState(false);
  const [comments, setComments] = useState([]);
  const [commentsState, setCommentsState] = useState("idle");
  const [commentsError, setCommentsError] = useState("");
  const [commentText, setCommentText] = useState("");
  const commentRequest = useRef(0);
  const commentSubmission = useRef(null);
  const currentCommentThread = useRef("");
  const [feedState, setFeedState] = useState("loading");
  const [revision, setRevision] = useState(0);
  const [pageError, setPageError] = useState(false);
  const [nextCursor, setNextCursor] = useState("");
  const [hasMore, setHasMore] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [playbackConfig, setPlaybackConfig] = useState(DEFAULT_PLAYBACK_CONFIG);
  const [feedRequestID, setFeedRequestID] = useState("");
  const [swipe, setSwipe] = useState(null);
  const wheelGesture = useRef(null);
  const transitionTimer = useRef(null);
  const feedMainRef = useRef(null);
  const pausedForLineup = useRef(null);
  const dragRef = useRef(null);
  const loadingMoreRef = useRef(false);
  const feedRequestIDRef = useRef("");
  const exposedRef = useRef(new Set());
  const preloadedVideoRef = useRef(new Set());
  const currentFeedScene = FEED_SCENES.find((scene) => scene.key === feedScene) || FEED_SCENES[0];

  // 同一账号静默续签 token 时保留当前热榜，只在切换身份时重新取首屏。
  const feedIdentity = feedScene === "hot" && session.token ? accessTokenUserID(session.token) || session.token : session.token;
  const tokenRef = useRef(session.token);
  tokenRef.current = session.token;

  const loadFeed = useCallback(() => {
    let live = true;
    const token = tokenRef.current;
    if (requiresAuthFeed(feedScene) && !token) {
      setSwipe(null);
      setItems([]);
      setIndex(0);
      setCommentsOpen(false);
      setPageError(false);
      setNextCursor("");
      setHasMore(false);
      setLoadingMore(false);
      setFeedState("auth");
      return () => {
        live = false;
      };
    }

    const requestID = createFeedRequestID(feedScene);
    feedRequestIDRef.current = requestID;
    dragRef.current = null;
    exposedRef.current = new Set();
    loadingMoreRef.current = false;
    setFeedRequestID(requestID);
    setNextCursor("");
    setHasMore(false);
    setLoadingMore(false);
    window.clearTimeout(transitionTimer.current);
    setSwipe(null);
    setIndex(0);
    setItems([]);
    setCommentsOpen(false);
    setFeedState("loading");
    setPageError(false);
    // StrictMode 会立即清理首次 effect，避免被取消的请求覆盖有效快照。
    Promise.resolve()
      .then(() => live && fetchFeedPage(feedScene, token, "", requestID))
      .then((data) => {
        if (!live) return;
        const nextItems = (data.items || []).map((item) => mapFeedItem(item, feedScene, requestID));
        setSwipe(null);
        setItems(nextItems);
        setLiked(viewerActionMap(nextItems, "liked"));
        setFavorited(viewerActionMap(nextItems, "favorited"));
        setIndex(0);
        setCommentsOpen(false);
        setNextCursor(data.next_cursor || "");
        setHasMore(Boolean(data.has_more && data.next_cursor));
        setFeedState("ready");
      })
      .catch((error) => {
        if (!live) return;
        if (error.status === 401 && requiresAuthFeed(feedScene)) {
          setItems([]);
          setIndex(0);
          setCommentsOpen(false);
          setNextCursor("");
          setHasMore(false);
          setFeedState("auth");
          return;
        }
        setItems([]);
        setFeedState("error");
      });
    return () => {
      live = false;
      feedRequestIDRef.current = "";
    };
  }, [feedScene, feedIdentity]);

  const loadMoreFeed = useCallback(() => {
    if (loadingMoreRef.current || feedState !== "ready" || !hasMore || !nextCursor || requiresAuthFeed(feedScene) && !session.token) {
      return;
    }

    const requestID = feedRequestIDRef.current || feedRequestID || createFeedRequestID(feedScene);
    loadingMoreRef.current = true;
    setLoadingMore(true);
    setPageError(false);
    fetchFeedPage(feedScene, session.token, nextCursor, requestID)
      .then((data) => {
        if (requestID !== feedRequestIDRef.current) return;
        const nextItems = (data.items || []).map((item) => mapFeedItem(item, feedScene, requestID));
        setItems((state) => appendFeedItems(state, nextItems));
        mergeViewerActions(nextItems, setLiked, "liked");
        mergeViewerActions(nextItems, setFavorited, "favorited");
        setNextCursor(data.next_cursor || "");
        setHasMore(Boolean(data.has_more && data.next_cursor));
      })
      .catch((error) => {
        if (requestID !== feedRequestIDRef.current) return;
        if (feedScene === "hot" && error.status === 410) {
          // 快照过期或已被另一端刷新。保留已加载的内容，刷到末尾再开新一轮。
          setNextCursor("");
          setHasMore(false);
          return;
        }
        setPageError(true);
        if (error.status === 401 && requiresAuthFeed(feedScene)) {
          session.clearAuth();
          onNavigate("/auth");
        }
      })
      .finally(() => {
        if (requestID !== feedRequestIDRef.current) return;
        loadingMoreRef.current = false;
        setLoadingMore(false);
      });
  }, [feedRequestID, feedScene, feedState, hasMore, nextCursor, onNavigate, session]);

  useEffect(() => {
    if (!session.token) {
      setFollowing({});
      return undefined;
    }

    let live = true;
    loadFollowingMap(session.token)
      .then((map) => {
        if (live) {
          setFollowing(map);
        }
      })
      .catch((error) => {
        if (error.status === 401) {
          session.clearAuth();
          onNavigate("/auth");
        }
      });
    return () => {
      live = false;
    };
  }, [onNavigate, session]);

  useEffect(() => {
    return loadFeed();
  }, [loadFeed, revision]);

  useEffect(() => {
    if (!session.token) {
      setPlaybackConfig(DEFAULT_PLAYBACK_CONFIG);
      preloadedVideoRef.current = new Set();
      return undefined;
    }

    let live = true;
    fetchPlaybackConfig(session.token)
      .then((config) => {
        if (live) {
          setPlaybackConfig(normalizePlaybackConfig(config));
        }
      })
      .catch((error) => {
        if (error.status === 401) {
          session.clearAuth();
          onNavigate("/auth");
          return;
        }
        if (live) {
          setPlaybackConfig(DEFAULT_PLAYBACK_CONFIG);
        }
      });
    return () => {
      live = false;
    };
  }, [onNavigate, session.clearAuth, session.token]);

  useEffect(() => {
    // 一整页都被删除过滤时继续沿原游标前进，预取本身不触发换榜。
    if (feedState === "ready" && !loadingMore && !pageError &&
        (items.length > 0 || feedScene === "hot") && index >= items.length - 3) {
      loadMoreFeed();
    }
  }, [feedScene, feedState, index, items.length, loadingMore, pageError, loadMoreFeed]);

  useEffect(() => {
    return () => {
      if (transitionTimer.current) {
        window.clearTimeout(transitionTimer.current);
      }
    };
  }, []);

  useEffect(() => {
    if (!swipe && index >= items.length && items.length > 0) {
      setIndex(items.length - 1);
    }
  }, [index, items.length, swipe]);

  const current = items[index];
  const commentThread = current ? `${current.video_id}:${current.request_id}` : "";
  currentCommentThread.current = commentThread;
  const visibleCurrent = swipe ? items[swipe.fromIndex] : current;
  const visibleNext = swipe ? items[swipe.toIndex] : null;
  const trackStyle = getFeedTrackStyle(swipe);

  const updateCurrentItem = useCallback((videoID, patch) => {
    setItems((state) => state.map((item) => (item.video_id === videoID ? { ...item, ...patch } : item)));
  }, []);

  useEffect(() => {
    if (!current || feedState !== "ready" || !session.token) return;
    const scene = current.feed_scene || feedScene;
    const requestID = current.request_id || feedRequestID;
    const exposureKey = `${scene}:${requestID}:${current.video_id}`;
    if (!requestID || exposedRef.current.has(exposureKey)) return;
    exposedRef.current.add(exposureKey);
    sendViewEventReport({
      video_id: current.video_id,
      scene,
      request_id: requestID,
      event_type: "exposed",
      watch_ms: 0,
      completed: false
    }, session.token).catch(() => exposedRef.current.delete(exposureKey));
  }, [current, feedRequestID, feedScene, feedState, session.token]);

  useEffect(() => {
    if (!current || feedState !== "ready" || !session.token) return undefined;
    let live = true;
    fetchPreloadVideos(session.token, current.video_id, playbackConfig.preload_count)
      .then((data) => {
        if (!live) return;
        prewarmVideoAssets(data.items || [], preloadedVideoRef.current);
      })
      .catch((error) => {
        if (error.status === 401 && requiresAuthFeed(feedScene)) {
          session.clearAuth();
          onNavigate("/auth");
        }
      });
    return () => {
      live = false;
    };
  }, [current?.video_id, feedScene, feedState, onNavigate, playbackConfig.preload_count, session.clearAuth, session.token]);

  const reportViewEvent = useCallback((item, event) => {
    if (!session.token || !item?.request_id) return;
    sendViewEventReport({
      video_id: item.video_id,
      scene: item.feed_scene,
      request_id: item.request_id,
      ...event
    }, session.token).catch(() => {});
  }, [session.token]);

  const reportPlaybackQoS = useCallback(
    (item, metrics) => {
      if (!session.token || !item?.video_id) return;
      const payload = buildPlaybackQoSPayload(metrics);
      if (!payload) return;
      apiRequest("/api/playback-qos-reports", {
        method: "POST",
        token: session.token,
        headers: {
          "Idempotency-Key": createPlaybackQoSKey(item, metrics)
        },
        body: {
          video_id: item.video_id,
          ...payload
        }
      }).catch((error) => {
        if (error.status === 401) {
          session.clearAuth();
          onNavigate("/auth");
        }
      });
    },
    [onNavigate, session.clearAuth, session.token]
  );

  const requireLogin = useCallback(() => {
    if (session.token) return true;
    onNavigate("/auth");
    return false;
  }, [onNavigate, session.token]);

  const toggleInteraction = useCallback(async (kind) => {
    if (!current || swipe || !requireLogin()) return;
    const videoID = current.video_id;
    const requestID = current.request_id;
    const isFollow = kind === "follow";
    const targetID = isFollow ? current.author_id : videoID;
    if (isFollow && targetID === session.user?.id) return;

    const key = `${kind}:${targetID}`;
    if (pendingInteractions.current.has(key)) return;
    pendingInteractions.current.add(key);
    setInteractions((state) => ({ ...state, [key]: { pending: true } }));

    const wasActive = { follow: following, like: liked, favorite: favorited }[kind][targetID];
    const path = isFollow ? `/api/users/me/following/${targetID}` : `/api/videos/${videoID}/${kind}`;
    let notice;
    try {
      const data = await apiRequest(path, {
        method: wasActive ? "DELETE" : "PUT",
        token: session.token,
        headers: { "Idempotency-Key": `web-${kind}-${targetID}-${Date.now()}` }
      });
      if (feedRequestIDRef.current !== requestID) return;
      if (isFollow) {
        setFollowing((state) => ({ ...state, [targetID]: Boolean(data.following) }));
        updateSessionRelationCount(session, data.following_count);
      } else {
        const setActive = kind === "like" ? setLiked : setFavorited;
        setActive((state) => ({ ...state, [videoID]: Boolean(data.active) }));
        const countField = `${kind}_count`;
        if (data[countField] != null) updateCurrentItem(videoID, { [countField]: data[countField] });
      }
    } catch (error) {
      if (feedRequestIDRef.current !== requestID) return;
      if (error.status === 401) {
        session.clearAuth();
        onNavigate("/auth");
      } else {
        const label = { like: "点赞", favorite: "收藏", follow: "关注" }[kind];
        notice = { videoID, requestID, message: `${wasActive ? "取消" : ""}${label}失败，请重试。` };
      }
    } finally {
      pendingInteractions.current.delete(key);
      setInteractions((state) => {
        const next = { ...state };
        if (notice) next[key] = notice;
        else delete next[key];
        return next;
      });
    }
  }, [current, swipe, requireLogin, session, following, liked, favorited, onNavigate, updateCurrentItem]);

  const commentVideoID = current?.video_id;

  const loadComments = useCallback(() => {
    if (!commentVideoID) return;
    const request = ++commentRequest.current;
    setCommentsState("loading");
    setCommentsError("");
    apiRequest(`/api/videos/${commentVideoID}/comments?limit=50`)
      .then((data) => {
        if (request !== commentRequest.current) return;
        const nextComments = data.items || [];
        setComments(nextComments);
        if (!data.has_more) {
          setItems((videos) => videos.map((video) =>
            video.video_id === commentVideoID && nextComments.length > Number(video.comment_count || 0)
              ? { ...video, comment_count: nextComments.length }
              : video
          ));
        }
        setCommentsState("ready");
      })
      .catch((error) => {
        if (request !== commentRequest.current) return;
        setCommentsError(error.message || "评论加载失败");
        setCommentsState("error");
      });
  }, [commentVideoID]);

  useEffect(() => {
    setCommentText("");
    setComments([]);
    setCommentsError("");
  }, [commentThread]);

  useEffect(() => {
    if (commentsOpen) loadComments();
    return () => { commentRequest.current++; };
  }, [commentsOpen, commentThread, loadComments]);

  async function submitComment() {
    if (!current || !requireLogin() || commentSubmission.current === commentThread) return;
    const content = commentText.trim();
    if (!content || commentsState === "loading") return;
    commentSubmission.current = commentThread;
    setCommentsState("sending");
    setCommentsError("");
    try {
      const data = await apiRequest(`/api/videos/${current.video_id}/comments`, {
        method: "POST",
        token: session.token,
        headers: {
          "Idempotency-Key": `web-comment-${current.video_id}-${Date.now()}`
        },
        body: { content }
      });
      updateCurrentItem(current.video_id, { comment_count: data.comment_count ?? Number(current.comment_count || 0) + 1 });
      if (currentCommentThread.current !== commentThread) return;
      setCommentText("");
      setComments((state) => [data, ...state.filter((item) => item.id !== data.id)]);
      setCommentsState("ready");
    } catch (error) {
      if (error.status === 401) {
        session.clearAuth();
        onNavigate("/auth");
        return;
      }
      if (currentCommentThread.current !== commentThread) return;
      setCommentsError(error.message || "评论发布失败");
      setCommentsState("sendError");
    } finally {
      if (commentSubmission.current === commentThread) commentSubmission.current = null;
    }
  }

  function getStageHeight() {
    return feedMainRef.current?.clientHeight || window.innerHeight || 1;
  }

  const refresh = () => setRevision(value => value + 1);
  const canRestartHot = feedScene === "hot" && feedState === "ready" && items.length > 0 &&
    index === items.length - 1 && !hasMore && !loadingMore && !pageError;

  function moveTo(nextIndex) {
    if (swipe || nextIndex === index || nextIndex < 0) return;
    if (nextIndex === items.length && canRestartHot) {
      refresh();
      return;
    }
    if (nextIndex >= items.length) return;
    if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      setIndex(nextIndex);
      return;
    }
    const direction = nextIndex > index ? "next" : "prev";
    const height = getStageHeight();
    if (transitionTimer.current) {
      window.clearTimeout(transitionTimer.current);
    }
    setSwipe({
      fromIndex: index,
      toIndex: nextIndex,
      direction,
      height,
      offset: 0,
      settling: ""
    });
    window.requestAnimationFrame(() => {
      setSwipe((state) =>
        state && state.fromIndex === index && state.toIndex === nextIndex
          ? {
              ...state,
              offset: direction === "next" ? -height : height,
              settling: "commit"
            }
          : state
      );
    });
    transitionTimer.current = window.setTimeout(() => {
      setIndex(nextIndex);
      setSwipe(null);
      transitionTimer.current = null;
    }, FEED_TRANSITION_MS);
  }

  function settleSwipe(drag, commit) {
    if (transitionTimer.current) window.clearTimeout(transitionTimer.current);
    const finish = () => {
      if (commit) setIndex(drag.toIndex);
      setSwipe(null);
      transitionTimer.current = null;
    };
    if (drag.reduceMotion) {
      finish();
      return;
    }
    setSwipe({
      fromIndex: drag.fromIndex,
      toIndex: drag.toIndex,
      direction: drag.direction,
      height: drag.height,
      offset: commit ? (drag.direction === "next" ? -drag.height : drag.height) : 0,
      settling: commit ? "commit" : "cancel"
    });
    transitionTimer.current = window.setTimeout(finish, FEED_TRANSITION_MS);
  }

  function handlePointerDown(event) {
    if (!event.isPrimary || event.button !== 0 || swipe || !current || isInteractiveTarget(event.target)) return;
    dragRef.current = {
      pointerId: event.pointerId,
      startX: event.clientX,
      startY: event.clientY,
      startTime: event.timeStamp,
      fromIndex: index,
      moved: false,
      reduceMotion: window.matchMedia("(prefers-reduced-motion: reduce)").matches
    };
    event.currentTarget.setPointerCapture(event.pointerId);
  }

  function handlePointerMove(event) {
    const drag = dragRef.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    const delta = event.clientY - drag.startY;
    const horizontal = Math.abs(event.clientX - drag.startX);
    if (Math.max(Math.abs(delta), horizontal) >= 8) drag.moved = true;
    if (!drag.direction) {
      if (Math.abs(delta) < 8 || Math.abs(delta) <= horizontal) return;
      const next = drag.fromIndex + (delta < 0 ? 1 : -1);
      if (next < 0 || (next >= items.length && !canRestartHot)) return;
      drag.restartHot = next === items.length;
      drag.direction = delta < 0 ? "next" : "prev";
      drag.toIndex = next;
      drag.height = getStageHeight();
    }
    if (!drag.reduceMotion && !drag.restartHot) {
      setSwipe({
        fromIndex: drag.fromIndex, toIndex: drag.toIndex, direction: drag.direction,
        height: drag.height, offset: clampSwipeOffset(drag.direction, delta, drag.height), settling: ""
      });
    }
    event.preventDefault();
  }

  function handlePointerEnd(event) {
    const drag = dragRef.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    dragRef.current = null;
    if (!drag.direction) {
      const travel = Math.hypot(event.clientX - drag.startX, event.clientY - drag.startY);
      if (!drag.moved && travel < 8 && event.type === "pointerup" && event.timeStamp - drag.startTime < 420) {
        feedMainRef.current?.querySelector(".video-stage:not([inert]) .player-toggle")?.click();
      }
      return;
    }
    const delta = event.clientY - drag.startY;
    const distance = Math.abs(clampSwipeOffset(drag.direction, delta, drag.height));
    const elapsed = Math.max(1, event.timeStamp - drag.startTime);
    const crossedThreshold = distance >= Math.min(drag.height * .20, 160);
    const flicked = distance >= 38 && distance / elapsed >= .46;
    const commit = event.type === "pointerup" && (crossedThreshold || flicked);
    if (drag.restartHot) {
      if (commit && canRestartHot) refresh();
      return;
    }
    settleSwipe(drag, commit);
  }

  useEffect(() => {
    const handleKeyDown = (event) => {
      if (event.defaultPrevented || event.isComposing || event.repeat || event.ctrlKey || event.metaKey || event.altKey) return;
      if (event.key === "Escape") {
        setCommentsOpen(false);
        return;
      }
      if (!items.length || swipe || document.querySelector("dialog[open], .account-menu[open]") || event.target?.closest?.("input, textarea, select, [contenteditable], dialog, .comment-panel")) return;
      switch (event.key.toLowerCase()) {
        case "arrowdown":
        case "j":
          if (index === items.length - 1 && !canRestartHot) break;
          event.preventDefault();
          moveTo(index + 1);
          break;
        case "arrowup":
        case "k":
          if (!index) break;
          event.preventDefault();
          moveTo(index - 1);
          break;
        case " ":
          if (!event.target?.closest?.("a, button, summary")) {
            const playButton = feedMainRef.current?.querySelector(".player-toggle");
            if (playButton) {
              event.preventDefault();
              playButton.click();
            }
          }
          break;
        case "l": toggleInteraction("like"); break;
        case "f": toggleInteraction("favorite"); break;
        case "r": toggleInteraction("follow"); break;
        case "c": setCommentsOpen(true); break;
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [index, items.length, toggleInteraction, swipe, canRestartHot]);

  useEffect(() => {
    const stage = feedMainRef.current;
    if (!stage || feedState !== "ready" || (items.length < 2 && !canRestartHot)) return;
    function onWheel(event) {
      if (!event.cancelable || event.ctrlKey || event.metaKey || event.shiftKey || Math.abs(event.deltaY) <= Math.abs(event.deltaX)) return;
      const direction = Math.sign(event.deltaY);
      const now = performance.now();
      const last = wheelGesture.current;
      // Trackpads emit a tail of smaller deltas after the user lifts their fingers.
      if (last && direction === last.direction && now - last.time < 180) {
        last.time = now;
        event.preventDefault();
        return;
      }
      wheelGesture.current = null;
      const next = index + direction;
      if (swipe || next < 0 || (next >= items.length && !canRestartHot)) return;
      event.preventDefault();
      wheelGesture.current = { direction, time: now };
      moveTo(next);
    }
    stage.addEventListener("wheel", onWheel, { passive: false });
    return () => stage.removeEventListener("wheel", onWheel);
  }, [feedState, index, items.length, swipe, canRestartHot]);

  const localCollection = feedScene === "timeline" && (feedState === "error" || (feedState === "ready" && !items.length));
  const lineup = useMemo(() => items.map(item => ({
    id: item.video_id,
    title: item.title || "未命名作品",
    cover: item.cover_url,
    detail: item.author
  })), [items]);

  function onLineupChange(open, changingItem) {
    const video = feedMainRef.current?.querySelector(".video-stage:not([inert]) video");
    if (open) {
      pausedForLineup.current = video && !video.paused ? video : null;
      pausedForLineup.current?.pause();
    } else {
      if (!changingItem && video && video === pausedForLineup.current && !document.hidden) video.play().catch(() => {});
      pausedForLineup.current = null;
    }
  }

  function stage(item, active) {
    const like = interactions[`like:${item.video_id}`];
    const favorite = interactions[`favorite:${item.video_id}`];
    const follow = interactions[`follow:${item.author_id}`];
    const notice = [like, favorite, follow]
      .filter((action) => action && action.videoID === item.video_id && action.requestID === item.request_id)
      .map((action) => action.message).join(" ");
    return <div key={item.video_id} className="feed-stage-layer">
      <VideoStage item={item} active={active}
        liked={Boolean(liked[item.video_id])} favorited={Boolean(favorited[item.video_id])}
        following={Boolean(following[item.author_id])} followBusy={follow?.pending}
        likeBusy={like?.pending} favoriteBusy={favorite?.pending} interactionNotice={notice}
        ownVideo={item.author_id === session.user?.id} viewerID={session.user?.id || 0}
        onLike={() => toggleInteraction("like")} onFavorite={() => toggleInteraction("favorite")} onFollow={() => toggleInteraction("follow")}
        onComment={() => setCommentsOpen(true)} onOpenAuthor={author => openPublicProfile(author, onNavigate)}
        onPlaybackQoS={reportPlaybackQoS} onViewEvent={reportViewEvent} />
    </div>;
  }

  return <main className="feed-layout" aria-label={currentFeedScene.label}>
    <h1 className="visually-hidden">{currentFeedScene.label}</h1>
    {localCollection ? <>
      <PhotoCollection />
      <div className="stream-status" role="status">
        <span className="status-dot" aria-hidden="true" />
        <span>{feedState === "error" ? "暂时无法连接最新视频" : "目前还没有最新视频"}</span>
        <button type="button" aria-label="重新加载" title="重新加载" onClick={refresh}><Icon name="refresh" /></button>
      </div>
    </> : <>
      <div className="screening-area">
        <section className={`feed-main${visibleCurrent && feedState === "ready" ? " has-video" : ""}`} ref={feedMainRef} aria-label="视频舞台"
          onPointerDown={handlePointerDown} onPointerMove={handlePointerMove}
          onPointerUp={handlePointerEnd} onPointerCancel={handlePointerEnd}>
          {feedState === "loading" && <FeedMessage icon="hourglass_top" title="正在加载视频…" />}
          {feedState === "auth" && <FeedMessage icon="lock" title={feedScene === "following" ? "登录后查看关注动态" : "登录后查看个性化推荐"} action="去登录" onAction={() => onNavigate("/auth")} />}
          {feedState === "error" && <FeedMessage icon="sync_problem" title="视频暂时无法加载" action="重新加载" onAction={refresh} />}
          {feedState === "ready" && !items.length && <FeedMessage icon="video_library" title={feedScene === "following" ? "关注的创作者还没有发布视频" : "这个频道暂时没有视频"} action="刷新" onAction={refresh} />}
          {visibleCurrent && feedState === "ready" && <div className={`feed-stage-wrap ${swipe ? "swiping" : ""}`}
            data-swipe={items.length > 1 || canRestartHot || undefined}>
            <div className="feed-stage-track" style={trackStyle}>
              {swipe?.direction === "prev" && visibleNext && stage(visibleNext, false)}
              {stage(visibleCurrent, !swipe)}
              {swipe?.direction === "next" && visibleNext && stage(visibleNext, false)}
            </div>
          </div>}
        </section>
        {current && feedState === "ready" && !commentsOpen && <>
          <button className="stream-refresh" type="button" aria-label="刷新" title="刷新视频" onClick={refresh}><Icon name="refresh" /></button>
          <ScreeningControls entries={lineup} index={index} onSelect={moveTo} disabled={Boolean(swipe)} restartHot={canRestartHot}
            loadingMore={loadingMore} pageError={pageError} onRetry={loadMoreFeed} onOpenChange={onLineupChange} />
          {pageError && index === items.length - 1 && <div className="page-retry" role="status">
            更多视频加载失败 <button type="button" onClick={loadMoreFeed}>重试</button>
          </div>}
        </>}
        <CommentPanel open={Boolean(current && commentsOpen)} value={commentText} onChange={setCommentText}
          onClose={() => setCommentsOpen(false)} onSubmit={submitComment} user={session.user || emptyProfile}
          count={current?.comment_count || 0} comments={comments} state={commentsState} error={commentsError}
          onRetry={loadComments} authenticated={Boolean(session.token && session.user)}
          onOpenUser={profile => openPublicProfile(profile, onNavigate)} />
      </div>
    </>}
  </main>;
}

function FeedMessage({ icon, title, action, onAction }) {
  return (
    <div className="feed-message" role="status">
      <Icon name={icon} />
      <strong>{title}</strong>
      {action && <button onClick={onAction}>{action}</button>}
    </div>
  );
}

function VideoStage({
  item,
  active,
  liked,
  favorited,
  following,
  followBusy,
  ownVideo,
  likeBusy,
  favoriteBusy,
  interactionNotice,
  onLike,
  onComment,
  onFavorite,
  onFollow,
  onPlaybackQoS,
  onViewEvent,
  viewerID,
  onOpenAuthor
}) {
  const cover = item.cover_url || image.stage;
  const media = item.media_url || cover;
  const showVideo = isVideoSource(media);
  const videoRef = useRef(null);
  const itemRef = useRef(item);
  const qosRef = useRef(createVideoQoSState(item.video_id));
  const activeRef = useRef(active);
  activeRef.current = active;

  useEffect(() => {
    const video = videoRef.current;
    if (!video || !showVideo) return undefined;
    // 回调与本次观看者一起捕获，换账号时重新建状态，旧视频时长不交给新账号。
    const state = createVideoViewState(item);
    let playing = !video.paused && video.readyState >= 3;
    const sample = (eligible = playing && activeRef.current && !document.hidden) => {
      const events = sampleVideoViewState(state, video.currentTime, video.duration, performance.now(), eligible, video.playbackRate);
      for (const event of events) onViewEvent?.(state.item, event);
    };
    const start = () => {
      sample(false);
      playing = true;
      sample();
    };
    const stop = () => {
      sample();
      playing = false;
      sample(false);
    };
    const seek = () => {
      playing = false;
      sample(false);
    };
    const resume = () => {
      sample(false);
      playing = !video.paused && video.readyState >= 3;
      sample();
    };
    const progress = () => sample();
    const listeners = { playing: start, timeupdate: progress, pause: stop, waiting: stop, seeking: seek, seeked: resume, ended: stop };
    for (const [type, listener] of Object.entries(listeners)) video.addEventListener(type, listener);
    document.addEventListener("visibilitychange", resume);
    window.addEventListener("pagehide", progress);
    sample();
    return () => {
      // video 是本次观看绑定的元素；切换 src 后不会读取下一条视频的时间。
      sample();
      for (const [type, listener] of Object.entries(listeners)) video.removeEventListener(type, listener);
      document.removeEventListener("visibilitychange", resume);
      window.removeEventListener("pagehide", progress);
    };
  }, [item.video_id, item.request_id, item.feed_scene, media, showVideo, viewerID]);

  useEffect(() => {
    itemRef.current = item;
  }, [item]);

  const flushQoS = useCallback(() => {
    const state = qosRef.current;
    if (!state || !state.playingStartedAt) return;
    const watchMs = Math.max(0, Math.round(performance.now() - state.playingStartedAt));
    if (watchMs <= 0 && state.stutterCount <= 0 && state.firstFrameMs === undefined) return;
    onPlaybackQoS?.(itemRef.current, {
      firstFrameMs: state.firstFrameMs,
      stutterCount: state.stutterCount,
      watchMs,
      reportID: state.reportID
    });
    qosRef.current = {
      ...createVideoQoSState(itemRef.current.video_id),
      loadStartedAt: performance.now()
    };
  }, [onPlaybackQoS]);

  useEffect(() => {
    qosRef.current = createVideoQoSState(item.video_id);
    if (active && showVideo) {
      qosRef.current.loadStartedAt = performance.now();
    }
    return () => {
      flushQoS();
    };
  }, [active, flushQoS, item.video_id, showVideo]);

  useEffect(() => {
    const video = videoRef.current;
    if (!video || !showVideo) return;
    if (active) {
      const playback = video.play();
      if (playback?.catch) {
        playback.catch(() => {});
      }
      return;
    }
    video.pause();
  }, [active, media, showVideo]);

  function handleLoadedData() {
    const state = qosRef.current;
    if (!active || !state || state.firstFrameMs !== undefined) return;
    const startedAt = state.loadStartedAt || performance.now();
    state.firstFrameMs = Math.max(0, Math.round(performance.now() - startedAt));
  }

  function handlePlaying() {
    const state = qosRef.current;
    if (!active || !state) return;
    if (!state.loadStartedAt) {
      state.loadStartedAt = performance.now();
    }
    if (!state.playingStartedAt) {
      state.playingStartedAt = performance.now();
    }
  }

  function handleWaiting() {
    const state = qosRef.current;
    if (!active || !state) return;
    state.stutterCount += 1;
  }

  return (
    <article className={`video-stage${showVideo ? "" : " is-still"}`} aria-label={item.title} inert={active ? undefined : ""}>
      <FallbackImage fallback={image.stage} className="stage-backdrop" src={cover} alt="" draggable={false} />
      {showVideo ? (
        <video
          key={`${item.video_id}:${item.request_id || ""}`}
          ref={videoRef}
          className="stage-media"
          src={media}
          poster={cover}
          autoPlay={active}
          muted
          loop
          playsInline
          preload={active ? "metadata" : "none"}
          onLoadedData={handleLoadedData}
          onPlaying={handlePlaying}
          onWaiting={handleWaiting}
          onPause={flushQoS}
          onEnded={flushQoS}
        />
      ) : (
        <FallbackImage fallback={image.stage} className="stage-media stage-image" src={media} alt="" draggable={false} />
      )}
      <div className="stage-vignette" />
      {showVideo && active && <span className="stage-paused" aria-hidden="true"><Icon name="play_arrow" /></span>}
      <div className="stage-overlay">
        <div className="creator-row">
          <button className="creator-profile-button" type="button" onClick={() => onOpenAuthor(profileFromFeedItem(item))}>
            <FallbackImage fallback={image.currentUser} src={item.avatar_url} alt="" />
            <span>{item.author}</span>
          </button>
          <button
            className="follow-button"
            type="button"
            aria-pressed={Boolean(following)}
            onClick={onFollow}
            disabled={followBusy || ownVideo}
          >
            {!ownVideo && !followBusy && <Icon name={following ? "done_all" : "plus"} />}
            {ownVideo ? "本人" : followBusy ? "处理中" : following ? "已关注" : "关注"}
          </button>
        </div>
        <div className="stage-copy">
          <h2>{item.title}</h2>
          {item.description && <p className="stage-description">{item.description}</p>}
          {interactionNotice && <p className="stage-notice" role="alert">{interactionNotice}</p>}
        </div>
        <div className="stage-dock">
          {showVideo && <PlayerControls key={`${item.video_id}:${media}:${item.request_id}`} videoRef={videoRef} />}
          <div className="action-rail" role="group" aria-label="影片互动">
            <ActionButton icon="favorite" name="点赞" label={formatMetric(item.like_count)} active={liked} pending={likeBusy} onClick={onLike} />
            <ActionButton icon="chat_bubble" name="评论" label={formatMetric(item.comment_count)} onClick={onComment} />
            <ActionButton icon="bookmark" name="收藏" label={formatMetric(item.favorite_count)} active={favorited} pending={favoriteBusy} onClick={onFavorite} />
          </div>
        </div>
      </div>
    </article>
  );
}

function PlayerControls({ videoRef }) {
  const [playing, setPlaying] = useState(false);
  const [muted, setMuted] = useState(true);
  const [position, setPosition] = useState(0);
  const [duration, setDuration] = useState(0);
  const [seekable, setSeekable] = useState(false);
  const [failed, setFailed] = useState(false);
  const [hasFrame, setHasFrame] = useState(false);
  const [canCrop, setCanCrop] = useState(false);
  const [showFullFrame, setShowFullFrame] = useState(false);

  useEffect(() => {
    const video = videoRef.current;
    if (!video) return;
    const syncPlayback = () => setPlaying(!video.paused && !video.ended);
    const syncMute = () => setMuted(video.muted);
    const syncTime = () => setPosition(video.currentTime || 0);
    const syncDuration = () => {
      setDuration(Number.isFinite(video.duration) ? video.duration : 0);
      setHasFrame(video.readyState >= 2);
      const ranges = video.seekable;
      setSeekable(ranges.length > 0 && ranges.end(ranges.length - 1) > ranges.start(0));
    };
    const measureFrame = () => {
      const { videoWidth, videoHeight, clientWidth, clientHeight } = video;
      if (!videoWidth || !videoHeight || !clientWidth || !clientHeight) {
        setCanCrop(false);
        return;
      }
      const mediaRatio = videoWidth / videoHeight;
      const stageRatio = clientWidth / clientHeight;
      const retained = Math.min(mediaRatio / stageRatio, stageRatio / mediaRatio);
      const croppedPixels = (1 - retained) * (mediaRatio > stageRatio ? videoWidth : videoHeight);
      setCanCrop((mediaRatio >= 1) === (stageRatio >= 1) && retained >= .8 && croppedPixels >= 1);
    };
    const syncFailure = () => setFailed(Boolean(video.error));
    const listeners = {
      play: syncPlayback, pause: syncPlayback, ended: syncPlayback, volumechange: syncMute,
      timeupdate: syncTime, durationchange: syncDuration, progress: syncDuration,
      canplay: syncDuration, error: syncFailure, loadstart: syncFailure,
      loadedmetadata: measureFrame, resize: measureFrame
    };
    syncPlayback();
    syncMute();
    syncTime();
    syncDuration();
    syncFailure();
    measureFrame();
    const resize = new ResizeObserver(measureFrame);
    resize.observe(video);
    for (const [type, listener] of Object.entries(listeners)) video.addEventListener(type, listener);
    return () => {
      resize.disconnect();
      for (const [type, listener] of Object.entries(listeners)) video.removeEventListener(type, listener);
    };
  }, [videoRef]);

  useEffect(() => {
    const video = videoRef.current;
    if (video) video.style.objectFit = canCrop && !showFullFrame ? "cover" : "contain";
  }, [canCrop, showFullFrame, videoRef]);

  function togglePlayback() {
    const video = videoRef.current;
    if (!video) return;
    if (video.error) video.load();
    if (video.paused) video.play().catch(() => {});
    else video.pause();
  }

  function formatTime(seconds) {
    const whole = Math.max(0, Math.floor(seconds));
    return `${Math.floor(whole / 60)}:${String(whole % 60).padStart(2, "0")}`;
  }

  const playLabel = failed ? "重新播放" : playing ? "暂停" : "播放";
  const fitLabel = showFullFrame ? "铺满画面" : "查看完整画面";
  return (
    <div className="player-controls" role="group" aria-label="播放控制" data-paused={hasFrame && !playing && !failed}>
      <button type="button" className="player-toggle" onClick={togglePlayback} aria-label={playLabel} title={playLabel}>
        <Icon name={failed ? "replay" : playing ? "pause" : "play_arrow"} />
      </button>
      {failed ? <span className="player-failure" role="status">视频暂时无法播放</span> : (
        <>
          <input
            className="playback-seek"
            type="range"
            aria-label="播放进度"
            aria-valuetext={`${formatTime(position)} / ${formatTime(duration)}`}
            min="0"
            max={duration || 1}
            step="0.1"
            value={Math.min(position, duration)}
            disabled={!duration || !seekable}
            style={{ "--elapsed": `${duration ? 100 * Math.min(1, position / duration) : 0}%` }}
            onChange={(event) => {
              const video = videoRef.current;
              video.currentTime = Number(event.target.value);
              setPosition(video.currentTime);
            }}
          />
          <span className="playback-time">
            <span>{formatTime(position)}</span><span aria-hidden="true">/</span><span>{formatTime(duration)}</span>
          </span>
        </>
      )}
      {canCrop && !failed && <button type="button" className="player-fit" aria-label={fitLabel} title={fitLabel}
        onClick={() => setShowFullFrame(value => !value)}>
        <svg className="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.65"
          strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
          <path d={showFullFrame ? "M4 10V4h6M4 4l6 6m10 4v6h-6m6 0-6-6" : "m4 4 6 6m0-6v6H4m16 10-6-6m0 6v-6h6"} />
        </svg>
      </button>}
      <button type="button" className="player-volume" aria-label={muted ? "取消静音" : "静音"} title={muted ? "取消静音" : "静音"}
        onClick={() => { videoRef.current.muted = !videoRef.current.muted; }}>
        <Icon name={muted ? "volume_off" : "volume_up"} />
      </button>
    </div>
  );
}

function ActionButton({ icon, name, label, active, pending, onClick }) {
  return (
    <button className="rail-button" type="button" aria-label={`${name} ${label}`} title={name} aria-pressed={active} aria-busy={pending} disabled={pending} onClick={onClick}>
      <Icon name={icon} />
      <span>{label}</span>
    </button>
  );
}

function CommentPanel({
  open, value, onChange, onSubmit, onClose, count, comments, state, error, onRetry, authenticated, onOpenUser
}) {
  const dialogRef = useRef(null);
  useEffect(() => {
    if (!open) return;
    const panel = dialogRef.current;
    const mobile = window.matchMedia("(max-width: 760px)");
    const show = () => {
      if (panel.open) panel.close();
      if (mobile.matches) panel.showModal();
      else panel.show();
    };
    show();
    mobile.addEventListener("change", show);
    return () => {
      mobile.removeEventListener("change", show);
      panel.close();
    };
  }, [open]);

  if (!open) return null;
  const sending = state === "sending";
  return (
    <dialog className="comment-panel" ref={dialogRef} aria-labelledby="comments-title"
      onCancel={(event) => { event.preventDefault(); onClose(); }}
      onClick={(event) => {
        if (event.target !== event.currentTarget) return;
        const bounds = event.currentTarget.getBoundingClientRect();
        if (event.clientY < bounds.top || event.clientY > bounds.bottom || event.clientX < bounds.left || event.clientX > bounds.right) onClose();
      }}>
      <header className="comment-header">
        <h2 id="comments-title">评论 <span>{formatMetric(count)}</span></h2>
        <button className="comment-close" type="button" aria-label="关闭评论" onClick={onClose}>
          <Icon name="close" />
        </button>
      </header>
      <div className="comment-list">
        {state === "loading" && <CommentMessage icon="hourglass_top" title="正在加载评论" />}
        {state === "error" && <CommentMessage icon="sync_problem" title="评论加载失败" action="重试" onAction={onRetry} />}
        {state === "ready" && comments.length === 0 && <CommentMessage icon="chat_bubble" title="暂无评论" />}
        {state !== "loading" && comments.map((comment) => (
          <article className="comment-item" key={comment.id}>
            <button className="comment-byline" type="button" onClick={() => onOpenUser(profileFromComment(comment))}>
              <FallbackImage fallback={image.currentUser} src={comment.user_avatar_url} alt="" />
              <strong>{comment.user_nickname || `用户_${comment.user_id}`}</strong>
            </button>
            <time dateTime={comment.created_at}>{formatRelativeTime(comment.created_at)}</time>
            <p>{comment.content}</p>
          </article>
        ))}
      </div>
      {state === "sendError" && <p className="comment-error" role="alert">{error}</p>}
      <form className="comment-form" onSubmit={(event) => { event.preventDefault(); onSubmit(); }}>
        <div className="comment-compose">
          <input value={value} onChange={(event) => onChange(event.target.value)} aria-label="评论内容"
            placeholder={authenticated ? "写下你的评论…" : "登录后发表评论"} disabled={!authenticated || sending} />
          <button type="submit" aria-label={sending ? "发送中" : "发送评论"} disabled={!authenticated || !value.trim() || state === "loading" || sending}>
            <Icon name="send" />
          </button>
        </div>
      </form>
    </dialog>
  );
}

function CommentMessage({ icon, title, action, onAction }) {
  return (
    <div className="comment-empty" role="status">
      <Icon name={icon} />
      <strong>{title}</strong>
      {action && <button type="button" onClick={onAction}>{action}</button>}
    </div>
  );
}

function MessagesPage({ session, onNavigate, onUnreadChange, unreadCount = 0 }) {
  const [items, setItems] = useState([]);
  const [nextCursor, setNextCursor] = useState("");
  const [hasMore, setHasMore] = useState(false);
  const [state, setState] = useState("loading");
  const [error, setError] = useState("");
  const [busyID, setBusyID] = useState(0);
  const [markingAll, setMarkingAll] = useState(false);

  const loadMessages = useCallback(
    (cursor = "", append = false) => {
      if (!session.token) {
        onNavigate("/auth");
        return Promise.resolve();
      }
      setState(append ? "loadingMore" : "loading");
      setError("");
      return fetchMessages(session.token, cursor)
        .then((data) => {
          const nextItems = data.items || [];
          setItems((current) => (append ? appendMessages(current, nextItems) : nextItems));
          setNextCursor(data.next_cursor || "");
          setHasMore(Boolean(data.has_more && data.next_cursor));
          setState("ready");
        })
        .catch((loadError) => {
          if (loadError.status === 401) {
            session.clearAuth();
            onNavigate("/auth");
            return;
          }
          setError(loadError.message || "消息加载失败");
          setState("error");
        });
    },
    [onNavigate, session]
  );

  useEffect(() => {
    loadMessages("", false);
  }, [loadMessages]);

  async function markMessageRead(message) {
    if (!message || message.is_read || busyID || markingAll) return;
    setBusyID(message.id);
    try {
      await markMessagesRead(session.token, [message.id]);
      setItems((current) =>
        current.map((item) => (item.id === message.id ? { ...item, is_read: true, read_at: new Date().toISOString() } : item))
      );
      await onUnreadChange();
    } catch (markError) {
      if (markError.status === 401) {
        session.clearAuth();
        onNavigate("/auth");
        return;
      }
      setError(markError.message || "已读操作失败");
    } finally {
      setBusyID(0);
    }
  }

  async function markAllRead() {
    if (markingAll || busyID || !canMarkRead) return;
    setMarkingAll(true);
    setError("");
    try {
      await markMessagesRead(session.token, []);
      setItems((current) => current.map((item) => ({ ...item, is_read: true, read_at: item.read_at || new Date().toISOString() })));
      await onUnreadChange();
    } catch (markError) {
      if (markError.status === 401) {
        session.clearAuth();
        onNavigate("/auth");
        return;
      }
      setError(markError.message || "全部已读失败");
    } finally {
      setMarkingAll(false);
    }
  }

  const canMarkRead = unreadCount > 0 || items.some((item) => !item.is_read);
  const loadingInitial = state === "loading" && items.length === 0;
  const loadingMore = state === "loadingMore";

  return (
    <main className="messages-page">
      <section className="messages-header">
        <div>
          <h1>消息中心</h1>
          {unreadCount > 0 && <span className="messages-count">{formatMetric(unreadCount)} 条未读</span>}
        </div>
        <div className="messages-actions">
          <button className="ghost-button compact" onClick={() => loadMessages("", false)} disabled={state === "loading" || loadingMore || markingAll || Boolean(busyID)}>
            <Icon name="refresh" />
            刷新
          </button>
          <button className="primary-button compact" onClick={markAllRead} disabled={markingAll || Boolean(busyID) || !canMarkRead || state === "loading" || loadingMore}>
            <Icon name="done_all" />
            {markingAll ? "处理中" : "全部已读"}
          </button>
        </div>
      </section>

      <section className="messages-list-wrap">
        {loadingInitial && <PageMessage icon="hourglass_top" title="正在加载消息" />}
        {state === "error" && items.length === 0 && (
          <PageMessage icon="sync_problem" title={error || "消息加载失败"} action="重试" onAction={() => loadMessages("", false)} />
        )}
        {state === "ready" && items.length === 0 && <PageMessage icon="notifications" title="暂无消息" />}
        {error && items.length > 0 && <p className="form-message" role="alert">{error}</p>}
        <div className="messages-list">
          {items.map((message) => {
            const actor = messageActor(message);
            const body = messageBody(message);
            return (
              <button
                className={`message-item ${message.is_read ? "read" : "unread"}`}
                key={message.id}
                type="button"
                onClick={() => markMessageRead(message)}
                disabled={message.is_read || Boolean(busyID) || markingAll}
              >
                <span className={`message-icon ${message.is_read ? "" : "active"}`}>
                  {actor && <UserPortrait className="message-avatar" src={actor.avatar_url} name={actor.nickname} />}
                  <span className={actor ? "message-kind" : ""}><Icon name={messageIcon(message.type)} /></span>
                </span>
                <span className="message-copy">
                  <strong>{message.title}</strong>
                  {body && <span className="message-content-text">{body}</span>}
                  {actor && <span className="message-author">{actor.nickname}</span>}
                </span>
                <span className="message-aside">
                  <time dateTime={message.created_at}>{formatRelativeTime(message.created_at)}</time>
                  <span className="message-state">{message.is_read ? "已读" : busyID === message.id ? "处理中" : "未读"}</span>
                </span>
              </button>
            );
          })}
        </div>
        {hasMore && (
          <button className="ghost-button messages-more" onClick={() => loadMessages(nextCursor, true)} disabled={loadingMore}>
            <Icon name="expand_more" />
            {loadingMore ? "加载中" : "加载更多"}
          </button>
        )}
      </section>
    </main>
  );
}

function PageMessage({ icon, title, action, onAction }) {
  return (
    <div className="page-message" role="status">
      <Icon name={icon} />
      <strong>{title}</strong>
      {action && <button onClick={onAction}>{action}</button>}
    </div>
  );
}

function UserPortrait({ className, src, name }) {
  if (src && src !== image.currentUser) return <FallbackImage className={className} src={src} fallback={image.currentUser} alt="" />;
  return <span className={`${className} user-initial`} aria-hidden="true">{Array.from((name || "").trim())[0] || <Icon name="person" />}</span>;
}

function ProfilePage({ session, onNavigate }) {
  const baseUser = session.user || emptyProfile;
  const [form, setForm] = useState({
    nickname: baseUser.nickname || "",
    avatar_url: baseUser.avatar_url || "",
    bio: baseUser.bio || ""
  });
  const [avatarFile, setAvatarFile] = useState(null);
  const avatarPreview = useFilePreview(avatarFile);
  const [workCount, setWorkCount] = useState(baseUser.work_count ?? baseUser.workCount);
  const [editing, setEditing] = useState(false);
  const [status, setStatus] = useState("");
  const [relationTab, setRelationTab] = useState("following");
  const [relationModalOpen, setRelationModalOpen] = useState(false);
  const [relationItems, setRelationItems] = useState([]);
  const [relationCursor, setRelationCursor] = useState("");
  const [relationHasMore, setRelationHasMore] = useState(false);
  const [relationState, setRelationState] = useState("idle");
  const [relationError, setRelationError] = useState("");
  const [relationFollowing, setRelationFollowing] = useState({});
  const [relationBusyID, setRelationBusyID] = useState(0);
  const relationRequest = useRef(0);
  const followingCount = baseUser.following_count ?? baseUser.followingCount ?? 0;
  const followerCount = baseUser.follower_count ?? baseUser.followerCount ?? 0;

  useEffect(() => {
    if (!session.token) {
      setRelationItems([]);
      setRelationCursor("");
      setRelationHasMore(false);
      setRelationFollowing({});
      setRelationState("ready");
      return undefined;
    }

    if (!relationModalOpen) return;
    let live = true;
    loadFollowingMap(session.token)
      .then((map) => {
        if (live) {
          setRelationFollowing(map);
        }
      })
      .catch((error) => {
        if (live && error.status === 401) {
          session.clearAuth();
          onNavigate("/auth");
        }
      });
    return () => {
      live = false;
    };
  }, [onNavigate, relationModalOpen, session]);

  const loadRelationPage = useCallback(
    async ({ reset = false, cursor = "" } = {}) => {
      if (!session.token) return;
      const requestID = ++relationRequest.current;
      const requestCursor = reset ? "" : cursor;
      setRelationState(reset ? "loading" : "loadingMore");
      setRelationError("");
      try {
        const path = relationListPath(relationTab, requestCursor);
        const data = await apiRequest(path, { token: session.token });
        if (requestID !== relationRequest.current) return;
        const items = data.items || [];
        setRelationItems((state) => (reset ? items : [...state, ...items]));
        setRelationCursor(data.next_cursor || "");
        setRelationHasMore(Boolean(data.has_more));
        if (relationTab === "following") {
          setRelationFollowing((state) => {
            const next = { ...state };
            for (const item of items) {
              next[item.user_id] = true;
            }
            return next;
          });
        }
        setRelationState("ready");
      } catch (error) {
        if (requestID !== relationRequest.current) return;
        if (error.status === 401) {
          session.clearAuth();
          onNavigate("/auth");
          return;
        }
        setRelationError(error.message || "关系列表加载失败");
        setRelationState("error");
      }
    },
    [onNavigate, relationTab, session]
  );

  useEffect(() => {
    setRelationItems([]);
    setRelationCursor("");
    setRelationHasMore(false);
    if (!session.token || !relationModalOpen) return;
    loadRelationPage({ reset: true });
    return () => { relationRequest.current += 1; };
  }, [loadRelationPage, relationModalOpen, relationTab, session.token]);

  function openRelationModal(tab) {
    setRelationTab(tab);
    setRelationModalOpen(true);
  }

  async function toggleRelationFollow(targetUserID) {
    if (!session.token) {
      onNavigate("/auth");
      return;
    }
    if (!targetUserID || targetUserID === baseUser.id) return;

    const currentFollowing = Boolean(relationFollowing[targetUserID]);
    setRelationBusyID(targetUserID);
    setRelationError("");
    try {
      const data = await apiRequest(`/api/users/me/following/${targetUserID}`, {
        method: currentFollowing ? "DELETE" : "PUT",
        token: session.token,
        headers: {
          "Idempotency-Key": `web-profile-follow-${targetUserID}-${Date.now()}`
        }
      });
      setRelationFollowing((state) => ({ ...state, [targetUserID]: Boolean(data.following) }));
      if (relationTab === "following" && !data.following) {
        setRelationItems((state) => state.filter((item) => item.user_id !== targetUserID));
      }
      updateSessionRelationCount(session, data.following_count);
      setRelationState("ready");
    } catch (error) {
      if (error.status === 401) {
        session.clearAuth();
        onNavigate("/auth");
        return;
      }
      setRelationError(error.message || "关注操作失败");
      setRelationState("error");
    } finally {
      setRelationBusyID(0);
    }
  }

  function editProfile() {
    setForm({ nickname: baseUser.nickname || "", avatar_url: baseUser.avatar_url || "", bio: baseUser.bio || "" });
    setAvatarFile(null);
    setStatus("");
    setEditing(true);
  }

  function closeEditor() {
    if (status === "保存中") return;
    setAvatarFile(null);
    setEditing(false);
  }

  async function handleSave(event) {
    event.preventDefault();
    if (status === "保存中") return;
    if (avatarFile && avatarFile.size > 20 * 1024 * 1024) {
      setStatus("请选择小于或等于 20 MB 的头像。");
      return;
    }
    setStatus("保存中");
    try {
      let avatarURL = form.avatar_url;
      if (avatarFile && session.token) {
        const uploaded = await uploadFile(avatarFile, "avatar", session.token);
        avatarURL = uploaded.url;
      }
      let profile = { ...baseUser, ...form };
      if (session.token) {
        profile = await apiRequest("/api/users/me", {
          method: "PATCH",
          token: session.token,
          body: {
            nickname: form.nickname,
            avatar_url: avatarURL,
            bio: form.bio
          }
        });
      }
      session.setAuth(session.token, profile);
      setAvatarFile(null);
      setStatus("已保存");
      setEditing(false);
    } catch (error) {
      setStatus(error.message || "保存失败");
    }
  }

  return (
    <main className="profile-page">
      <section className="profile-hero">
        <div className="profile-summary">
          <UserPortrait className="profile-avatar" src={baseUser.avatar_url} name={baseUser.nickname || baseUser.account} />
          <div>
            <p className="profile-kicker">个人主页</p>
            <h1>{baseUser.nickname || baseUser.account}</h1>
            {baseUser.bio && <p className="profile-bio">{baseUser.bio}</p>}
          </div>
          <div className="profile-stats" aria-label="资料统计">
            <button
              className={relationModalOpen && relationTab === "following" ? "active" : ""}
              type="button"
              onClick={() => openRelationModal("following")}
            >
              <strong>{formatMetric(followingCount)}</strong>
              关注
            </button>
            <button
              className={relationModalOpen && relationTab === "followers" ? "active" : ""}
              type="button"
              onClick={() => openRelationModal("followers")}
            >
              <strong>{formatMetric(followerCount)}</strong>
              粉丝
            </button>
            <span><strong>{formatOptionalMetric(workCount)}</strong>作品</span>
          </div>
          <button className="profile-edit-button" onClick={editProfile}>
            <Icon name="manage_accounts" /> 编辑资料
          </button>
        </div>
      </section>

      <WorksSection path="/api/users/me/videos" token={session.token} title="我的作品" onCount={setWorkCount} onUnauthorized={() => {
        session.clearAuth();
        onNavigate("/auth");
      }} onPublish={() => onNavigate("/upload")} />
      {relationModalOpen && (
        <RelationModal
          tab={relationTab}
          items={relationItems}
          state={relationState}
          error={relationError}
          hasMore={relationHasMore}
          following={relationFollowing}
          busyID={relationBusyID}
          currentUserID={baseUser.id}
          onTabChange={setRelationTab}
          onClose={() => setRelationModalOpen(false)}
          onRetry={() => loadRelationPage({ reset: true })}
          onLoadMore={() => loadRelationPage({ reset: false, cursor: relationCursor })}
          onToggleFollow={toggleRelationFollow}
        />
      )}
      {!editing && status === "已保存" && <p className="page-feedback" role="status">资料已保存</p>}
      {editing && (
        <PageDialog label="编辑资料" className="edit-dialog" onClose={closeEditor}>
          <form className="profile-modal profile-form" onSubmit={handleSave}>
            <header>
              <h2>编辑资料</h2>
              <button className="icon-button small" type="button" onClick={closeEditor} disabled={status === "保存中"} aria-label="关闭">
                <Icon name="close" />
              </button>
            </header>
            <label>
              <span>昵称</span>
              <input required disabled={status === "保存中"} value={form.nickname} onChange={(event) => setForm({ ...form, nickname: event.target.value })} />
            </label>
            <label>
              <span>头像</span>
              <span className="file-picker avatar-picker">
                <span className="avatar-upload-preview">
                  {avatarPreview || form.avatar_url ? (
                    <FallbackImage fallback={image.currentUser} src={avatarPreview || form.avatar_url} alt="" />
                  ) : (
                    <Icon name="person" />
                  )}
                </span>
                <span className="file-picker-copy">
                  <strong>{avatarFile ? avatarFile.name : "选择头像文件"}</strong>
                  <small>JPG、PNG 或 WebP，最大 20 MB</small>
                </span>
                <input type="file" disabled={status === "保存中"} accept=".jpg,.jpeg,.png,.webp" onChange={(event) => setAvatarFile(event.target.files?.[0] || null)} />
              </span>
            </label>
            <label>
              <span>简介</span>
              <textarea disabled={status === "保存中"} value={form.bio} onChange={(event) => setForm({ ...form, bio: event.target.value })} rows={4} />
            </label>
            {status && status !== "保存中" && <p className="form-message" role="alert">{status}</p>}
            <button className="primary-button" disabled={status === "保存中"}>
              {status === "保存中" ? "保存中…" : "保存"}
            </button>
          </form>
        </PageDialog>
      )}
    </main>
  );
}

function PublicProfilePage({ userID, onNavigate }) {
  const [profile, setProfile] = useState(() => readPublicProfile(userID));
  const [profileState, setProfileState] = useState("idle");
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    setProfile(readPublicProfile(userID));
  }, [userID]);

  useEffect(() => {
    let live = true;
    setProfileState("loading");
    apiRequest(`/api/users/${userID}`)
      .then((data) => {
        if (!live) return;
        const nextProfile = normalizePublicProfile(data);
        setProfile(nextProfile);
        if (nextProfile) {
          savePublicProfile(nextProfile);
        }
        setProfileState("ready");
      })
      .catch((error) => {
        if (!live) return;
        setProfileState(error.message || "资料加载失败");
      });
    return () => {
      live = false;
    };
  }, [attempt, userID]);

  const displayProfile = profile || {
    id: userID,
    nickname: `用户_${userID}`,
    avatar_url: image.currentUser,
    bio: ""
  };

  return (
    <main className="profile-page">
      <section className="profile-hero">
        <div className="profile-summary public-profile-summary">
          <UserPortrait className="profile-avatar" src={displayProfile.avatar_url} name={displayProfile.nickname} />
          <div>
            <p className="profile-kicker">创作者主页</p>
            <h1>{displayProfile.nickname || `用户_${userID}`}</h1>
            {displayProfile.bio && <p className="profile-bio">{displayProfile.bio}</p>}
            {profileState !== "idle" && profileState !== "loading" && profileState !== "ready" && (
              <p className="form-message" role="alert">{profileState} <button className="text-action" onClick={() => setAttempt((count) => count + 1)}>重试</button></p>
            )}
          </div>
          <div className="profile-stats public-profile-stats" aria-label="资料统计">
            <span>
              <strong>{formatOptionalMetric(displayProfile.following_count)}</strong>
              关注
            </span>
            <span>
              <strong>{formatOptionalMetric(displayProfile.follower_count)}</strong>
              粉丝
            </span>
            <span>
              <strong>{formatOptionalMetric(displayProfile.work_count)}</strong>
              作品
            </span>
          </div>
          <button className="ghost-button compact public-back-button" type="button" onClick={() => onNavigate("/timeline")}>
            <Icon name="home" />
            最新视频
          </button>
        </div>
      </section>

      <WorksSection key={userID} title="公开作品" path={`/api/users/${userID}/videos`} />
    </main>
  );
}

function WorksSection({ path, token, title, onPublish, onCount, onUnauthorized }) {
  const [videos, setVideos] = useState([]);
  const [offset, setOffset] = useState(0);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [selectedWork, setSelectedWork] = useState(null);
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;
  const limit = 12;

  useEffect(() => {
    let live = true;
    setLoading(true);
    setError("");
    apiRequest(`${path}?limit=${limit}&offset=${offset}`, { token })
      .then((data) => {
        if (!live) return;
        const page = data.items || [];
        setVideos((current) => {
          if (!offset) return page;
          const seen = new Set(current.map((video) => video.id));
          return [...current, ...page.filter((video) => !seen.has(video.id))];
        });
        setHasMore(page.length === limit);
        if (page.length < limit) onCount?.(offset + page.length);
      })
      .catch((loadError) => {
        if (!live) return;
        if (loadError.status === 401 && unauthorized.current) unauthorized.current();
        else setError(loadError.message || "作品加载失败");
      })
      .finally(() => { if (live) setLoading(false); });
    return () => { live = false; };
  }, [path, token, offset, attempt, onCount]);

  return (
    <section className="works-card" aria-label={title}>
      <header>
        <h2>{title}</h2>
        {onPublish && <button className="ghost-button compact" onClick={onPublish}>
          <Icon name="publish" /> 发布作品
        </button>}
      </header>
      {videos.length === 0 && loading && <PageMessage icon="hourglass_top" title="正在加载作品" />}
      {videos.length === 0 && !loading && !error && <PageMessage icon="movie" title="暂无作品" />}
      {videos.length > 0 && (
        <div className="work-list">
          {videos.map((video) => (
            <button className="work-item" key={video.id || video.video_id} onClick={() => setSelectedWork(video)}>
              <div className="work-thumb">
                <FallbackImage fallback={image.stage} src={video.cover_url} alt="" loading="lazy" />
                <Icon name="play_arrow" />
              </div>
              <div className="work-meta">
                <h3>{video.title || "未命名作品"}</h3>
                <p>{formatMetric(video.like_count)} 点赞 · {formatMetric(video.comment_count)} 评论</p>
              </div>
            </button>
          ))}
        </div>
      )}
      {error && <PageMessage icon="sync_problem" title={error} action="重试" onAction={() => setAttempt((count) => count + 1)} />}
      {hasMore && !error && (
        <button className="ghost-button works-more" disabled={loading} onClick={() => setOffset((value) => value + limit)}>
          {loading ? "加载中…" : "加载更多"}
        </button>
      )}
      {selectedWork && <WorkViewer video={selectedWork} onClose={() => setSelectedWork(null)} />}
    </section>
  );
}

function PageDialog({ label, className, children, onClose }) {
  const dialogRef = useRef(null);
  useEffect(() => {
    const dialog = dialogRef.current;
    const trigger = document.activeElement;
    dialog.showModal();
    return () => {
      dialog.close();
      if (trigger instanceof HTMLElement && trigger.isConnected) trigger.focus({ preventScroll: true });
    };
  }, []);

  return (
    <dialog className={`page-dialog ${className}`} ref={dialogRef} aria-label={label}
      onCancel={(event) => { event.preventDefault(); onClose(); }}
      onClick={(event) => {
        if (event.target !== event.currentTarget) return;
        const rect = event.currentTarget.getBoundingClientRect();
        if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) onClose();
      }}>
      {children}
    </dialog>
  );
}

function RelationList({
  tab,
  items,
  state,
  error,
  hasMore,
  following,
  busyID,
  currentUserID,
  onRetry,
  onLoadMore,
  onToggleFollow
}) {
  const loading = state === "loading";
  const loadingMore = state === "loadingMore";

  if (loading) {
    return <p className="card-empty">正在加载关系</p>;
  }

  if (state === "error" && items.length === 0) {
    return (
      <div className="card-empty">
        <span>{error || "关系列表加载失败"}</span>
        <button className="ghost-button compact" type="button" onClick={onRetry}>
          重试
        </button>
      </div>
    );
  }

  return (
    <div className="relation-list-wrap">
      {items.length === 0 && <p className="card-empty">{tab === "following" ? "暂无关注" : "暂无粉丝"}</p>}
      <div className="relation-list">
        {items.map((item) => {
          const isSelf = item.user_id === currentUserID;
          const isFollowing = Boolean(following[item.user_id]);
          return (
            <article className="relation-item" key={`${tab}-${item.user_id}`}>
              <FallbackImage fallback={image.currentUser} src={item.avatar_url} alt="" />
              <div>
                <strong>{item.nickname || `用户_${item.user_id}`}</strong>
                <p>{item.bio || "这个用户还没有填写简介。"}</p>
                <span>{formatRelativeTime(item.followed_at)}</span>
              </div>
              <button
                className={`relation-follow-button ${isFollowing ? "active" : ""}`}
                type="button"
                onClick={() => onToggleFollow(item.user_id)}
                disabled={Boolean(busyID) || isSelf}
              >
                {isSelf ? "本人" : busyID === item.user_id ? "处理中" : isFollowing ? "已关注" : "关注"}
              </button>
            </article>
          );
        })}
      </div>
      {state === "error" && items.length > 0 && <p className="form-message">{error || "加载失败"}</p>}
      {hasMore && (
        <button className="ghost-button compact relation-more-button" type="button" onClick={onLoadMore} disabled={loadingMore}>
          {loadingMore ? "加载中" : "加载更多"}
        </button>
      )}
    </div>
  );
}

function RelationModal({
  tab,
  items,
  state,
  error,
  hasMore,
  following,
  busyID,
  currentUserID,
  onTabChange,
  onClose,
  onRetry,
  onLoadMore,
  onToggleFollow
}) {
  return (
    <PageDialog label="关注与粉丝" className="relation-modal" onClose={onClose}>
        <header>
          <div>
            <h2>关注与粉丝</h2>
          </div>
          <div className="relation-modal-actions">
            <div className="relation-tabs">
              <button className={tab === "following" ? "active" : ""} aria-pressed={tab === "following"} type="button" onClick={() => onTabChange("following")}>
                关注
              </button>
              <button className={tab === "followers" ? "active" : ""} aria-pressed={tab === "followers"} type="button" onClick={() => onTabChange("followers")}>
                粉丝
              </button>
            </div>
            <button className="icon-button small" type="button" onClick={onClose} aria-label="关闭关系弹窗">
              <Icon name="close" />
            </button>
          </div>
        </header>
        <RelationList
          tab={tab}
          items={items}
          state={state}
          error={error}
          hasMore={hasMore}
          following={following}
          busyID={busyID}
          currentUserID={currentUserID}
          onRetry={onRetry}
          onLoadMore={onLoadMore}
          onToggleFollow={onToggleFollow}
        />
    </PageDialog>
  );
}

function WorkViewer({ video, onClose }) {
  const media = video.media_url || video.cover_url || image.stage;
  const cover = video.cover_url || image.stage;
  const [playbackError, setPlaybackError] = useState(false);

  return (
    <PageDialog label={video.title || "作品预览"} className="work-viewer" onClose={onClose}>
        <header>
          <div>
            <h2>{video.title || "作品"}</h2>
            <p>{formatMetric(video.like_count || 0)} 点赞 · {formatMetric(video.comment_count || 0)} 评论</p>
          </div>
          <button className="icon-button small" type="button" onClick={onClose} aria-label="关闭">
            <Icon name="close" />
          </button>
        </header>
        <div className="work-viewer-stage">
          {playbackError ? <p role="status">视频暂时无法播放</p> : isVideoSource(media) ? (
            <video src={media} poster={cover} controls autoPlay playsInline onError={() => setPlaybackError(true)} />
          ) : (
            <FallbackImage fallback={image.stage} src={cover} alt="" />
          )}
        </div>
    </PageDialog>
  );
}

function useFilePreview(file) {
  const [url, setURL] = useState("");
  useEffect(() => {
    if (!file) {
      setURL("");
      return;
    }
    const objectURL = URL.createObjectURL(file);
    setURL(objectURL);
    return () => URL.revokeObjectURL(objectURL);
  }, [file]);
  return url;
}

function UploadPage({ session, onNavigate }) {
  const [form, setForm] = useState({ title: "", description: "" });
  const [videoFile, setVideoFile] = useState(null);
  const [coverFile, setCoverFile] = useState(null);
  const videoPreview = useFilePreview(videoFile);
  const coverPreview = useFilePreview(coverFile);
  const [previewError, setPreviewError] = useState(false);
  const [status, setStatus] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const publishKey = useRef("");
  const uploadedFiles = useRef(new WeakMap());

  async function getUploadURL(file, kind) {
    const existing = uploadedFiles.current.get(file);
    if (existing) return existing;
    const pending = uploadFile(file, kind, session.token)
      .then((data) => data.url)
      .catch((error) => {
        uploadedFiles.current.delete(file);
        throw error;
      });
    uploadedFiles.current.set(file, pending);
    return pending;
  }

  async function handleSubmit(event) {
    event.preventDefault();
    if (submitting) return;
    const title = form.title.trim();
    const description = form.description.trim();
    const bytes = new TextEncoder();
    if (!title || bytes.encode(title).length > 128 || bytes.encode(description).length > 512) {
      setStatus(!title ? "请输入视频标题。" : "请缩短标题或简介。标题最多 128 字节，简介最多 512 字节，常用汉字占 3 字节。");
      return;
    }
    if (!videoFile || !coverFile || videoFile.size > 512 * 1024 * 1024 || coverFile.size > 20 * 1024 * 1024) {
      setStatus("请选择 512 MB 以内的视频和 20 MB 以内的封面。");
      return;
    }
    setSubmitting(true);
    setStatus("");
    try {
      const [mediaURL, coverURL] = await Promise.all([getUploadURL(videoFile, "video"), getUploadURL(coverFile, "cover")]);
      if (!publishKey.current) publishKey.current = `web-upload-${Date.now()}-${Math.random().toString(36).slice(2)}`;
      await apiRequest("/api/videos", {
        method: "POST", token: session.token,
        headers: { "Idempotency-Key": publishKey.current },
        body: { title, description, media_url: mediaURL, cover_url: coverURL }
      });
      onNavigate("/profile");
    } catch (error) {
      setStatus(error.message || "发布失败，请再试一次。");
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <main className="upload-page">
      <header className="secondary-heading"><h1>发布视频</h1></header>
      {!session.token ? (
        <PageMessage icon="lock" title="登录后即可发布作品" action="去登录" onAction={() => onNavigate("/auth")} />
      ) : (
        <div className="upload-grid">
          <form className="upload-form" onSubmit={handleSubmit} onChange={() => { publishKey.current = ""; setStatus(""); }}>
            <fieldset disabled={submitting}>
              <div className="upload-assets">
                <label className="file-picker">
                  <Icon name="movie" />
                  <span className="file-picker-copy"><strong>{videoFile?.name || "选择视频文件"}</strong><small>MP4、MOV 或 WebM · 最大 512 MB · 最长 10 分钟</small></span>
                  <Icon className="picker-action" name={videoFile ? "refresh" : "plus"} />
                  <input type="file" aria-label="视频文件" required accept=".mp4,.mov,.webm" onChange={(event) => {
                    setVideoFile(event.target.files?.[0] || null);
                    setPreviewError(false);
                  }} />
                </label>
                <label className="file-picker">
                  <Icon name="image" />
                  <span className="file-picker-copy"><strong>{coverFile?.name || "选择封面图片"}</strong><small>JPG、PNG 或 WebP · 最大 20 MB</small></span>
                  <Icon className="picker-action" name={coverFile ? "refresh" : "plus"} />
                  <input type="file" aria-label="封面图片" required accept=".jpg,.jpeg,.png,.webp" onChange={(event) => setCoverFile(event.target.files?.[0] || null)} />
                </label>
              </div>
              <label className="field-label">
                <span>标题</span>
                <input required value={form.title} placeholder="为作品起个名字" onChange={(event) => setForm({ ...form, title: event.target.value })} />
              </label>
              <label className="field-label">
                <span>简介 <small>选填</small></span>
                <textarea rows={3} value={form.description} placeholder="介绍一下这部作品" onChange={(event) => setForm({ ...form, description: event.target.value })} />
              </label>
              {status && <p className="form-message" role="alert">{status}</p>}
              <button className="page-primary" type="submit">{submitting ? "发布中…" : "发布作品"}</button>
            </fieldset>
          </form>
          <section className="upload-preview" aria-label="作品预览">
            <h2>作品预览</h2>
            <div className="preview-frame">
              {videoPreview && !previewError ? (
                <video src={videoPreview} poster={coverPreview || undefined} controls playsInline preload="metadata" onError={() => setPreviewError(true)} />
              ) : coverPreview ? <img src={coverPreview} alt="所选封面" /> : (
                <div className="preview-empty"><Icon name="movie" /><span>等待选择文件</span></div>
              )}
            </div>
            {previewError && <p className="preview-note" role="status">浏览器无法预览此视频。</p>}
            {form.title && <h3>{form.title}</h3>}
            {form.description && <p>{form.description}</p>}
          </section>
        </div>
      )}
    </main>
  );
}

function normalizeRoute(pathname) {
  if (pathname === "/login") return "/auth";
  if (pathname === "/me") return "/profile";
  if (/^\/users\/\d+$/.test(pathname)) return pathname;
  if (["/", "/auth", "/recommend", "/timeline", "/following", "/hotfeed", "/profile", "/upload", "/messages"].includes(pathname)) {
    return pathname;
  }
  return "/timeline";
}

function feedSceneFromRoute(route) {
  const scene = FEED_SCENES.find((item) => item.route === route);
  return scene?.key || FEED_SCENES[0].key;
}

function navigate(path, setRoute, replace = false) {
  const nextPath = normalizeRoute(path);
  if (window.location.pathname !== nextPath) window.history[replace ? "replaceState" : "pushState"]({}, "", nextPath);
  setRoute(nextPath);
}

function logout(session, setRoute) {
  // 登出凭 refresh Cookie 撤销服务端会话,不依赖 access token——过期了也能真正登出。
  apiRequest("/api/sessions/current", {
    method: "DELETE"
  }).catch(() => {});
  session.clearAuth();
  navigate("/timeline", setRoute);
}

function requiresAuthFeed(scene) {
  return scene === "following" || scene === "recommend";
}

function createFeedRequestID(scene) {
  const random = Math.random().toString(36).slice(2, 8);
  return `web-${scene}-${Date.now()}-${random}`;
}

// Web 端使用本浏览器持久化的随机 ID，清除站点数据后会生成新 ID。
function guestDeviceID() {
  const stored = localStorage.getItem(DEVICE_KEY);
  if (stored) return stored;
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  const id = Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
  try {
    localStorage.setItem(DEVICE_KEY, id);
  } catch {
    // 存储空间不足时沿用无设备标识的游标模式。
    return "";
  }
  return id;
}

async function fetchFeedPage(scene, token, cursor = "", requestID = "") {
  const limit = 10;
  if (scene === "recommend") {
    return apiRequest("/api/feed-queries", {
      method: "POST",
      token,
      body: {
        scene,
        cursor,
        limit,
        context: {
          request_id: requestID
        }
      }
    });
  }

  const params = new URLSearchParams({ scene, limit: String(limit) });
  if (cursor) {
    params.set("cursor", cursor);
  }
  const headers = scene === "hot" && !token ? { "X-Device-ID": guestDeviceID() } : {};
  return apiRequest(`/api/feed-items?${params.toString()}`, { token, headers });
}

async function fetchMessages(token, cursor = "") {
  const params = new URLSearchParams({ limit: "20" });
  if (cursor) {
    params.set("cursor", cursor);
  }
  return apiRequest(`/api/messages?${params.toString()}`, { token });
}

async function fetchPlaybackConfig(token) {
  const params = new URLSearchParams({
    platform: "Web",
    network_type: detectNetworkType()
  });
  return apiRequest(`/api/playback-config?${params.toString()}`, { token });
}

async function fetchPreloadVideos(token, currentVideoID, limit) {
  const params = new URLSearchParams({
    current_video_id: String(currentVideoID || 0),
    limit: String(limit || DEFAULT_PLAYBACK_CONFIG.preload_count)
  });
  return apiRequest(`/api/preload-videos?${params.toString()}`, { token });
}

async function markMessagesRead(token, messageIDs = []) {
  return apiRequest("/api/messages", {
    method: "PATCH",
    token,
    body: {
      message_ids: messageIDs
    }
  });
}

function appendFeedItems(currentItems, nextItems) {
  if (!nextItems.length) return currentItems;
  const seen = new Set(currentItems.map((item) => item.video_id));
  const merged = [...currentItems];
  for (const item of nextItems) {
    if (seen.has(item.video_id)) continue;
    seen.add(item.video_id);
    merged.push(item);
  }
  return merged;
}

function appendMessages(currentItems, nextItems) {
  if (!nextItems.length) return currentItems;
  const seen = new Set(currentItems.map((item) => item.id));
  const merged = [...currentItems];
  for (const item of nextItems) {
    if (seen.has(item.id)) continue;
    seen.add(item.id);
    merged.push(item);
  }
  return merged;
}

function viewerActionMap(items, field) {
  const map = {};
  for (const item of items) {
    if (item?.video_id && item[field]) {
      map[item.video_id] = true;
    }
  }
  return map;
}

function mergeViewerActions(items, setMap, field) {
  if (!items.length) return;
  setMap((state) => {
    const next = { ...state };
    for (const item of items) {
      if (item?.video_id) {
        next[item.video_id] = Boolean(item[field]);
      }
    }
    return next;
  });
}

function normalizePlaybackConfig(config) {
  const preloadCount = Number(config?.preload_count);
  const bufferMs = Number(config?.buffer_ms);
  return {
    platform: config?.platform || DEFAULT_PLAYBACK_CONFIG.platform,
    network_type: config?.network_type || DEFAULT_PLAYBACK_CONFIG.network_type,
    preload_count: Number.isFinite(preloadCount) ? Math.max(1, Math.min(10, preloadCount)) : DEFAULT_PLAYBACK_CONFIG.preload_count,
    buffer_ms: Number.isFinite(bufferMs) && bufferMs > 0 ? bufferMs : DEFAULT_PLAYBACK_CONFIG.buffer_ms
  };
}

function detectNetworkType() {
  const connection = navigator.connection || navigator.mozConnection || navigator.webkitConnection;
  const raw = String(connection?.effectiveType || connection?.type || "").toLowerCase();
  if (raw.includes("wifi")) return "WiFi";
  if (raw.includes("5g")) return "5G";
  if (raw.includes("4g")) return "4G";
  if (raw.includes("3g")) return "3G";
  return DEFAULT_PLAYBACK_CONFIG.network_type;
}

function prewarmVideoAssets(items, loadedSet) {
  for (const item of items) {
    const coverKey = `cover:${item.cover_url || ""}`;
    if (item.cover_url && !loadedSet.has(coverKey)) {
      const imagePreload = new Image();
      imagePreload.src = item.cover_url;
      loadedSet.add(coverKey);
    }
    prewarmVideoMetadata(item.media_url, loadedSet);
  }
}

function prewarmVideoMetadata(url, loadedSet) {
  const mediaURL = String(url || "").trim();
  const mediaKey = `metadata:${mediaURL}`;
  if (!mediaURL || loadedSet.has(mediaKey) || typeof document === "undefined") return;
  loadedSet.add(mediaKey);

  const probe = document.createElement("video");
  probe.preload = "metadata";
  probe.src = mediaURL;
  probe.muted = true;
  probe.playsInline = true;
  probe.setAttribute("aria-hidden", "true");
  probe.style.position = "absolute";
  probe.style.width = "1px";
  probe.style.height = "1px";
  probe.style.opacity = "0";
  probe.style.pointerEvents = "none";

  let timer = 0;
  const cleanup = () => {
    window.clearTimeout(timer);
    probe.removeEventListener("loadedmetadata", cleanup);
    probe.removeEventListener("canplay", cleanup);
    probe.removeEventListener("error", cleanup);
    probe.removeAttribute("src");
    probe.load();
    probe.remove();
  };

  probe.addEventListener("loadedmetadata", cleanup);
  probe.addEventListener("canplay", cleanup);
  probe.addEventListener("error", cleanup);
  timer = window.setTimeout(cleanup, 4000);
  document.body.appendChild(probe);
  probe.load();
}

function createVideoViewState(item) {
  return {
    item: { video_id: item.video_id, feed_scene: item.feed_scene, request_id: item.request_id },
    position: null,
    sampledAt: 0,
    eligible: false,
    watchMs: 0,
    ranges: [],
    playReported: false,
    completeReported: false
  };
}

function sampleVideoViewState(state, position, duration, now, eligible, playbackRate = 1) {
  const previous = state.position;
  const elapsed = (now - state.sampledAt) / 1000;
  const wasEligible = state.eligible;
  state.position = position;
  state.sampledAt = now;
  state.eligible = eligible;
  if (!eligible || !wasEligible || previous === null || !Number.isFinite(position) || position < 0 || elapsed <= 0 || playbackRate <= 0) return [];

  const looped = position < previous;
  const distance = looped ? duration - previous + position : position - previous;
  // seeking 事件会重置采样；额外拒绝无法由实际播放时间解释的跳跃。
  if (!Number.isFinite(distance) || distance <= 0 || distance > elapsed * playbackRate + 0.25) return [];
  state.watchMs += Math.min(elapsed, distance / playbackRate) * 1000;
  const ranges = looped ? [[previous, duration], [0, position]] : [[previous, position]];
  const merged = [];
  for (const range of [...state.ranges, ...ranges].sort((a, b) => a[0] - b[0])) {
    const last = merged[merged.length - 1];
    if (last && range[0] <= last[1]) last[1] = Math.max(last[1], range[1]);
    else merged.push([...range]);
  }
  state.ranges = merged;
  const covered = merged.reduce((sum, range) => sum + range[1] - range[0], 0);
  const completed = Number.isFinite(duration) && duration > 0 && covered >= duration * 0.95;
  const events = [];
  // 正向播放信号要求累计有效观看 3 秒；短视频真实完播也可形成正反馈。
  if (!state.playReported && (Math.round(state.watchMs) >= 3000 || completed)) {
    state.playReported = true;
    events.push({ event_type: "play", watch_ms: Math.round(state.watchMs), completed: false });
  }
  if (!state.completeReported && completed) {
    state.completeReported = true;
    events.push({ event_type: "complete", watch_ms: Math.round(state.watchMs), completed: true });
  }
  return events;
}

function createVideoQoSState(videoID) {
  return {
    videoID,
    reportID: `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
    loadStartedAt: 0,
    playingStartedAt: 0,
    firstFrameMs: undefined,
    stutterCount: 0
  };
}

function buildPlaybackQoSPayload(metrics) {
  const watchMs = Math.max(0, Math.round(Number(metrics?.watchMs || 0)));
  const stutterCount = Math.max(0, Math.round(Number(metrics?.stutterCount || 0)));
  const firstFrameNumber = Number(metrics?.firstFrameMs);
  const firstFrameMs = Number.isFinite(firstFrameNumber) ? Math.max(0, Math.round(firstFrameNumber)) : undefined;
  if (watchMs <= 0 && stutterCount <= 0 && firstFrameMs === undefined) return null;
  return {
    ...(firstFrameMs === undefined ? {} : { first_frame_ms: firstFrameMs }),
    stutter_count: stutterCount,
    watch_ms: watchMs
  };
}

function createPlaybackQoSKey(item, metrics) {
  return `web-qos-${item.video_id}-${metrics?.reportID || Date.now()}`;
}

function readStoredUser() {
  try {
    const raw = localStorage.getItem(USER_KEY);
    return raw ? JSON.parse(raw) : null;
  } catch {
    return null;
  }
}

function publicUserIDFromRoute(route) {
  const match = /^\/users\/(\d+)$/.exec(route);
  if (!match) return 0;
  return Number(match[1]);
}

function openPublicProfile(profile, onNavigate) {
  const normalized = normalizePublicProfile(profile);
  if (!normalized?.id) return;
  savePublicProfile(normalized);
  onNavigate(`/users/${normalized.id}`);
}

function normalizePublicProfile(profile) {
  if (!profile) return null;
  const id = Number(profile.id || profile.user_id || profile.author_id || 0);
  if (!id) return null;
  const followingCount = valueOrUndefined(profile.following_count ?? profile.followingCount);
  const followerCount = valueOrUndefined(profile.follower_count ?? profile.followerCount);
  return {
    id,
    nickname: profile.nickname || profile.author || profile.user_nickname || `用户_${id}`,
    avatar_url: profile.avatar_url || profile.user_avatar_url || profile.author_avatar_url || image.currentUser,
    bio: profile.bio || profile.description || "",
    work_count: valueOrUndefined(profile.work_count ?? profile.workCount),
    ...(followingCount === undefined ? {} : { following_count: followingCount }),
    ...(followerCount === undefined ? {} : { follower_count: followerCount })
  };
}

function valueOrUndefined(value) {
  if (value === undefined || value === null || value === "") return undefined;
  const number = Number(value);
  return Number.isFinite(number) ? number : undefined;
}

function profileFromFeedItem(item) {
  return {
    id: item.author_id,
    nickname: item.author,
    avatar_url: item.avatar_url,
    bio: item.author_bio || ""
  };
}

function profileFromComment(comment) {
  return {
    id: comment.user_id,
    nickname: comment.user_nickname || `用户_${comment.user_id}`,
    avatar_url: comment.user_avatar_url || image.currentUser,
    bio: ""
  };
}

function messageActor(message) {
  const id = Number(message?.actor_id || 0);
  const nickname = (message?.actor_nickname || legacyMessageActorName(message?.content) || (id ? `用户_${id}` : "")).trim();
  if (!id && !nickname) return null;
  return {
    id,
    nickname: nickname || `用户_${id}`,
    avatar_url: message?.actor_avatar_url || image.currentUser
  };
}

function messageBody(message) {
  const content = String(message?.content || "").trim();
  if (message?.actor_id || message?.actor_nickname) return content;
  return content.replace(/^用户\s*\d+\s*/, "").trim() || content;
}

function legacyMessageActorName(content) {
  const match = /^用户\s*(\d+)/.exec(String(content || "").trim());
  return match ? `用户_${match[1]}` : "";
}

function messageIcon(type) {
  switch (String(type || "").toUpperCase()) {
    case "LIKE":
      return "favorite";
    case "COMMENT":
      return "chat_bubble";
    case "FOLLOW":
      return "person_add";
    case "SYSTEM":
      return "campaign";
    default:
      return "notifications";
  }
}

function formatBadgeCount(count) {
  const value = Number(count || 0);
  if (!Number.isFinite(value) || value <= 0) return "";
  return value > 99 ? "99+" : String(value);
}

function readPublicProfiles() {
  try {
    const raw = localStorage.getItem(PUBLIC_PROFILE_KEY);
    return raw ? JSON.parse(raw) : {};
  } catch {
    return {};
  }
}

function readPublicProfile(userID) {
  return readPublicProfiles()[String(userID)] || null;
}

function savePublicProfile(profile) {
  const profiles = readPublicProfiles();
  profiles[String(profile.id)] = profile;
  localStorage.setItem(PUBLIC_PROFILE_KEY, JSON.stringify(profiles));
}

// refreshPromise 做单飞:并发 401 只发一次刷新请求,避免刷新风暴。
let refreshPromise = null;
// onAccessTokenRefreshed 由 App 组件注册,刷新成功后回写 React 状态和 localStorage。
let onAccessTokenRefreshed = null;

function registerSessionRefreshHandler(handler) {
  onAccessTokenRefreshed = handler;
}

// tryRefreshSession 凭 httpOnly Cookie 调刷新接口,失败返回 null 交给调用点处理。
async function tryRefreshSession() {
  if (!refreshPromise) {
    refreshPromise = fetch("/api/sessions/refresh", {
      method: "POST",
      credentials: "same-origin"
    })
      .then((response) => (response.ok ? response.json() : null))
      .catch(() => null)
      .finally(() => {
        refreshPromise = null;
      });
  }
  return refreshPromise;
}

async function sendViewEventReport(body, token) {
  for (let attempt = 0; ; attempt++) {
    try {
      return await apiRequest("/api/video-view-events", { method: "POST", token, body, keepalive: true });
    } catch (error) {
      if (attempt >= 1 || error.status && error.status < 500) throw error;
      // 使用同一 request_id 和事件类型重试，服务端唯一键避免重复训练样本。
      await new Promise((resolve) => window.setTimeout(resolve, 500));
    }
  }
}

function accessTokenUserID(token) {
  try {
    const payload = token.split(".")[1].replace(/-/g, "+").replace(/_/g, "/");
    const userID = Number(JSON.parse(atob(payload)).uid);
    return Number.isSafeInteger(userID) && userID > 0 ? userID : 0;
  } catch {
    return 0;
  }
}

async function apiRequest(path, options = {}, retried = false) {
  const headers = {
    Accept: "application/json",
    ...(options.headers || {})
  };
  if (options.body) headers["Content-Type"] = "application/json";
  if (options.token) headers.Authorization = `Bearer ${options.token}`;

  const response = await fetch(path, {
    method: options.method || "GET",
    headers,
    body: options.body ? JSON.stringify(options.body) : undefined,
    keepalive: options.keepalive
  });

  if (!response.ok) {
    let message = "请求失败";
    try {
      const data = await response.json();
      if (data.error) message = data.error;
      if (data.message) message = data.message;
    } catch {
      message = response.statusText || message;
    }
    const error = new Error(message);
    error.status = response.status;

    // 401 时先尝试无感刷新一次再重试;sessions 接口自身不重试,避免刷新循环。
    if (response.status === 401 && !retried && !path.startsWith("/api/sessions")) {
      const refreshed = await tryRefreshSession();
      if (refreshed && refreshed.access_token) {
        // 只比对请求归属；签名和有效性仍由服务端校验。换账号后的 Cookie 不能替旧请求授权。
        if (options.token && (!accessTokenUserID(options.token) || accessTokenUserID(options.token) !== accessTokenUserID(refreshed.access_token))) throw error;
        if (onAccessTokenRefreshed) onAccessTokenRefreshed(refreshed.access_token);
        return apiRequest(path, { ...options, token: refreshed.access_token }, true);
      }
    }
    throw error;
  }

  if (response.status === 204) return null;
  return response.json();
}

async function uploadFile(file, kind, token) {
  const data = new FormData();
  data.append("file", file);
  data.append("kind", kind);

  const response = await fetch("/api/uploads", {
    method: "POST",
    headers: {
      Accept: "application/json",
      Authorization: `Bearer ${token}`
    },
    body: data
  });

  if (!response.ok) {
    let message = "上传失败";
    try {
      const payload = await response.json();
      if (payload.error) message = payload.error;
      if (payload.message) message = payload.message;
    } catch {
      message = response.statusText || message;
    }
    throw new Error(message);
  }

  return response.json();
}

async function loadFollowingMap(token) {
  const next = {};
  let cursor = "";
  for (let page = 0; page < 20; page++) {
    const data = await apiRequest(relationListPath("following", cursor, 100), { token });
    for (const item of data.items || []) {
      next[item.user_id] = true;
    }
    if (!data.has_more || !data.next_cursor) {
      break;
    }
    cursor = data.next_cursor;
  }
  return next;
}

function relationListPath(tab, cursor = "", limit = 20) {
  const params = new URLSearchParams({ limit: String(limit) });
  if (cursor) {
    params.set("cursor", cursor);
  }
  const resource = tab === "followers" ? "followers" : "following";
  return `/api/users/me/${resource}?${params.toString()}`;
}

function updateSessionRelationCount(session, followingCount) {
  if (!session.user || !Number.isFinite(Number(followingCount))) return;
  session.setAuth(session.token, {
    ...session.user,
    following_count: Number(followingCount),
    followingCount: Number(followingCount)
  });
}

function mapFeedItem(item, feedScene = "timeline", requestID = "") {
  return {
    video_id: item.video_id,
    author_id: item.author_id,
    title: item.title,
    media_url: item.media_url,
    cover_url: item.cover_url,
    like_count: item.like_count,
    comment_count: item.comment_count,
    favorite_count: item.favorite_count,
    liked: Boolean(item.liked),
    favorited: Boolean(item.favorited),
    author: item.author_nickname || `创作者_${item.author_id}`,
    avatar_url: item.author_avatar_url || image.currentUser,
    description: item.description || "",
    feed_scene: feedScene,
    request_id: requestID
  };
}

function isVideoSource(url) {
  return /\.(mp4|webm|ogg|mov)(\?|#|$)/i.test(url || "");
}

function formatMetric(value) {
  const number = Number(value || 0);
  if (number >= 100000000) return `${trimMetric(number / 100000000, number >= 1000000000 ? 0 : 1)}亿`;
  if (number >= 10000) return `${trimMetric(number / 10000, number >= 100000 ? 0 : 1)}万`;
  return String(number);
}

function formatOptionalMetric(value) {
  if (value === undefined || value === null) return "...";
  return formatMetric(value);
}

function trimMetric(value, digits) {
  return value.toFixed(digits).replace(/\.0$/, "");
}

function getFeedTrackStyle(swipe) {
  if (!swipe) {
    return {
      transform: "translate3d(0, 0, 0)"
    };
  }
  const base = swipe.direction === "prev" ? -swipe.height : 0;
  return {
    transform: `translate3d(0, ${base + swipe.offset}px, 0)`,
    transition: swipe.settling ? `transform ${FEED_TRANSITION_MS}ms cubic-bezier(0.16, 1, 0.3, 1)` : "none"
  };
}

function clampSwipeOffset(direction, delta, height) {
  if (direction === "next") {
    return Math.max(-height, Math.min(0, delta));
  }
  return Math.min(height, Math.max(0, delta));
}

function isInteractiveTarget(target) {
  return Boolean(target?.closest?.("button, a, input, textarea, select, .comment-panel"));
}

function formatRelativeTime(value) {
  const time = new Date(value).getTime();
  if (!Number.isFinite(time)) return "";
  const seconds = Math.max(0, Math.floor((Date.now() - time) / 1000));
  if (seconds < 60) return "刚刚";
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} 分钟前`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} 小时前`;
  const days = Math.floor(hours / 24);
  if (days < 7) return `${days} 天前`;
  return new Date(value).toLocaleDateString("zh-CN");
}

export default App;
