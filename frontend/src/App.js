import {
  Button,
  ConfigProvider,
  DatePicker,
  Form,
  Input,
  theme as antdTheme,
} from 'antd';
import { useEffect, useRef, useState } from 'react';
import dayjs from 'dayjs';
import './App.css';

// Point at a local backend with REACT_APP_API=http://localhost:7771/api/v1
const api = process.env.REACT_APP_API || 'https://bibleplan.jordanbonecutter.com/api/v1'

const PLAN_DAYS = 365;
const DAY_MS = 24 * 60 * 60 * 1000;

const fontText = "'Source Serif 4 Variable', Georgia, 'Times New Roman', serif";

// Mirrors the CSS variables in index.css.
const palettes = {
  light: { accent: '#1e3f6e', link: '#1e3f6e', leaf: '#fffefa', ink: '#1b1d22', soft: '#5a5e68', border: '#8f897b', bad: '#a3212f' },
  dark: { accent: '#4474ba', link: '#9dbdeb', leaf: '#1a1e26', ink: '#ece8de', soft: '#a5a8b0', border: '#6b7382', bad: '#f08a94' },
};

const darkQuery = typeof window.matchMedia === 'function'
  ? window.matchMedia('(prefers-color-scheme: dark)')
  : null;

function usePrefersDark() {
  const [dark, setDark] = useState(darkQuery ? darkQuery.matches : false);

  useEffect(() => {
    if (!darkQuery) return;
    const onChange = (e) => setDark(e.matches);
    darkQuery.addEventListener('change', onChange);
    return () => darkQuery.removeEventListener('change', onChange);
  }, []);

  return dark;
}

// Which day of the plan today is, for a plan started on `start`.
function planDay(start) {
  const day = Math.floor((Date.now() - start.valueOf()) / DAY_MS) + 1;
  return Math.min(PLAN_DAYS, Math.max(1, day));
}

// A plan that starts on a later date begins at the start of that day; one
// that starts today or earlier keeps the time of day it was picked at.
function startsLater(date) {
  return date.isAfter(dayjs(), 'day');
}

function planStart(date) {
  return startsLater(date) ? date.startOf('day') : date;
}

// "Isaiah 9:7-21,10:1-4" -> "Isaiah 9:7–21, 10:1–4"; "Psalms 1 &2" -> "Psalms 1, 2"
function pretty(passage) {
  return passage.replace(/\s*[,&]\s*/g, ', ').replace(/-/g, '–');
}

function Leaf({ day, readings, status, starts }) {
  return <section className="leaf" aria-label="Reading preview" aria-live="polite">
    <span className="ribbon" aria-hidden="true"/>
    <p className="eyebrow">{starts ? `Starts ${starts}` : 'Today’s reading'}</p>
    <p className="day">
      Day {day}{' '}<span className="day-of">of {PLAN_DAYS}</span>
    </p>
    <div className="progress" aria-hidden="true">
      <span style={{width: `${(day / PLAN_DAYS) * 100}%`}}/>
    </div>
    <ol className={`readings ${status === 'loading' ? 'is-loading' : ''}`}>
      {readings.length > 0
        ? readings.map(passage => <li key={passage}>{pretty(passage)}</li>)
        : [0, 1, 2, 3].map(i => <li className="placeholder" key={i}>&mdash;</li>)}
    </ol>
    {status === 'error' &&
      <p className="leaf-error">The reading for this date couldn&rsquo;t be loaded. Try again in a moment.</p>}
  </section>
}

function Plan() {
  const [form] = Form.useForm();
  const opened = useRef(Date.now());
  const trap = useRef(null);
  // The picture of a code to type in, and the token that goes back with it.
  const [captcha, setCaptcha] = useState({ token: '', image: '' });

  // Each code can be tried once, so a new one is fetched after every attempt.
  const newCaptcha = () => {
    form.setFieldValue('code', '');
    return fetch(`${api}/captcha`)
      .then(r => {
        if (!r.ok) throw new Error(`captcha request failed: ${r.status}`);
        return r.json();
      })
      .then(c => setCaptcha({ token: c.token || '', image: c.image || '' }))
      .catch(err => {
        console.log(err);
        setCaptcha({ token: '', image: '' });
      });
  };

  useEffect(() => {
    newCaptcha();
    // Once, when the form first appears.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const startDate = Form.useWatch('date', form);
  const [preview, setPreview] = useState({ status: 'loading', readings: [], day: 1 });
  const [signup, setSignup] = useState({ kind: 'idle', text: '' });

  useEffect(() => {
    if (!startDate) return;
    const controller = new AbortController();
    const start = planStart(startDate);
    const day = planDay(start);
    const starts = startsLater(startDate) ? startDate.format('D MMMM') : null;
    setPreview(prev => ({ ...prev, status: 'loading', day, starts }));

    fetch(`${api}/reading?start=${encodeURIComponent(start.toDate().toJSON())}`, { signal: controller.signal })
      .then(r => {
        if (!r.ok) throw new Error(`reading request failed: ${r.status}`);
        return r.json();
      })
      .then(readings => setPreview({ status: 'ready', readings, day, starts }))
      .catch(err => {
        if (err.name === 'AbortError') return;
        console.log(err);
        setPreview({ status: 'error', readings: [], day, starts });
      });

    return () => controller.abort();
  }, [startDate]);

  const onFinish = async ({ email, date, code }) => {
    setSignup({ kind: 'busy', text: '' });
    try {
      const resp = await fetch(`${api}/plan`, {
        method: 'PUT',
        body: JSON.stringify({
          email,
          startDay: planStart(date).toDate(),
          // The API uses these to tell people from bots.
          website: trap.current ? trap.current.value : '',
          elapsed: Date.now() - opened.current,
          captcha: captcha.token,
          code,
        }),
      });
      newCaptcha();
      if (resp.status === 200)
        setSignup({ kind: 'ok', text: `Almost there. We sent a link to ${email}. Open it to confirm your address and your readings will begin.` });
      else
        setSignup({ kind: 'err', text: `Couldn’t sign you up: ${await resp.text()}` });
    } catch (err) {
      setSignup({ kind: 'err', text: `Couldn’t sign you up: ${err.message}` });
    }
  };

  return <main>
    <div className="hero">
      <div>
        <header className="masthead">
          <h1>M&rsquo;Cheyne Bible Reading Plan</h1>
          <p className="lede">
            This plan covers the whole bible in a year with the Psalms,
            Proverbs, and New Testament covered twice. Sign up to receive
            a daily email with your reading plan.
          </p>
        </header>

        <Form
          className="signup"
          form={form}
          layout="vertical"
          size="large"
          requiredMark={false}
          initialValues={{ date: dayjs() }}
          onFinish={onFinish}
        >
          <Form.Item
            name="date"
            label="Start date"
            extra="Begin today at Genesis 1, choose the day you started to pick up where you are, or pick a later date to start then."
            rules={[{ required: true, message: 'Choose a start date' }]}
          >
            <DatePicker
              format="D MMMM YYYY"
              allowClear={false}
              inputReadOnly
              minDate={dayjs().subtract(PLAN_DAYS - 1, 'day')}
              maxDate={dayjs().add(1, 'year')}
            />
          </Form.Item>
          <Form.Item
            name="email"
            label="Email"
            extra="We’ll email you a link to confirm. Already signed up? Submitting again moves your start date."
            normalize={value => (value || '').trim()}
            rules={[{ required: true, type: 'email', message: 'Enter your email address' }]}
          >
            <Input type="email" autoComplete="email" placeholder="you@example.com"/>
          </Form.Item>
          {/* People never see this field; a bot that fills in every input gives itself away. */}
          <div className="trap" aria-hidden="true">
            <label>
              Website
              <input ref={trap} type="text" name="website" tabIndex={-1} autoComplete="off"/>
            </label>
          </div>
          <Form.Item
            name="code"
            label="Type the numbers you see"
            rules={[{ required: true, whitespace: true, message: 'Type the numbers shown in the picture' }]}
          >
            <div className="captcha">
              {captcha.image
                ? <img src={captcha.image} alt="Five numbers to type into the box"/>
                : <span className="captcha-missing">The numbers couldn&rsquo;t be loaded.</span>}
              <Form.Item name="code" noStyle>
                <Input inputMode="numeric" autoComplete="off" maxLength={12} placeholder="12345" aria-label="Type the numbers you see"/>
              </Form.Item>
              <button type="button" className="captcha-new" onClick={newCaptcha}>Show different numbers</button>
            </div>
          </Form.Item>
          <Button type="primary" htmlType="submit" loading={signup.kind === 'busy'}>
            Send me the readings
          </Button>
          <p className={`status status-${signup.kind}`} role="status">{signup.text}</p>
        </Form>
      </div>

      <Leaf {...preview}/>
    </div>

    <section className="letter">
      <header>
        <p className="eyebrow">From the pastor&rsquo;s letter</p>
        <h2>Why he drew up the calendar</h2>
      </header>
      <div className="letter-body">
        <p>
          <span className="salutation">My dear flock,</span>&mdash;The
          approach of another year stirs up within me new desires for your
          salvation, and for the growth of those of you who are saved.
          &ldquo;God is my record how greatly I long after you all in the
          bowels of Jesus Christ.&rdquo; What the coming year is to bring
          forth who can tell? There is plainly a weight lying on the
          spirits of all good men, and a looking for some strange work of
          judgment upon this land. There is a need now to ask that solemn
          question&#8288;&mdash;&ldquo;If in the land of peace wherein thou
          trustedst, they wearied thee, then how wilt thou do in the
          swelling of Jordan?&rdquo;
        </p>
        <p>
          Those believers will stand firmest who have no dependence upon
          self or upon creatures, but upon Jehovah our Righteousness. We
          must be driven more to our Bibles, and to the mercy-seat, if we
          are to stand in the evil day. Then we shall be able to say, like
          David&#8288;&mdash;&ldquo;The proud have had me greatly in derision, yet
          have I not declined from Thy law.&rdquo; &ldquo;Princes have
          persecuted me without a cause, but my heart standeth in awe of
          Thy word.&rdquo;
        </p>
        <p>
          It has long been in my mind to prepare a scheme of Scripture
          reading, in which as many as were made willing by God might
          agree, so that the whole Bible might be read once by you in the
          year, and all might be feeding in the same portion of the green
          pasture at the same time.
        </p>
        <p className="signature">
          <strong>Robert Murray M&rsquo;Cheyne</strong>
          to his congregation at St Peter&rsquo;s, Dundee, December 1842
        </p>
      </div>
    </section>
  </main>
}

// Reached from the "cancel your plan" link at the bottom of each email.
function Cancel({ email }) {
  const [state, setState] = useState({ kind: 'idle', text: '' });

  const cancel = async () => {
    setState({ kind: 'busy', text: '' });
    try {
      const resp = await fetch(`${api}/plan`, {
        method: 'DELETE',
        body: JSON.stringify({ email }),
      });
      if (resp.status === 200)
        setState({ kind: 'ok', text: '' });
      else
        setState({ kind: 'err', text: `Couldn’t cancel your plan: ${await resp.text()}` });
    } catch (err) {
      setState({ kind: 'err', text: `Couldn’t cancel your plan: ${err.message}` });
    }
  };

  const home = <a href={window.location.pathname}>Back to the reading plan</a>;

  return <main className="cancel">
    <header className="masthead">
      <h1>{state.kind === 'ok' ? 'Your plan is cancelled' : 'Cancel your plan'}</h1>
      <p className="lede">
        {state.kind === 'ok'
          ? <>No more readings will be sent to <b>{email}</b>. You can sign up again whenever you like.</>
          : <>This stops the daily readings sent to <b>{email}</b>.</>}
      </p>
    </header>
    {state.kind !== 'ok' &&
      <Button type="primary" size="large" loading={state.kind === 'busy'} onClick={cancel}>
        Cancel my plan
      </Button>}
    <p className={`status status-${state.kind}`} role="status">{state.text}</p>
    <p className="cancel-back">{home}</p>
  </main>
}

// Reached from the link in the confirmation email. A sign-up only counts once
// the button here is pressed.
function Confirm({ token }) {
  const [state, setState] = useState({ kind: 'idle', text: '' });

  const confirm = async () => {
    setState({ kind: 'busy', text: '' });
    try {
      const resp = await fetch(`${api}/plan/confirm`, {
        method: 'POST',
        body: JSON.stringify({ token }),
      });
      if (resp.status === 200)
        setState({ kind: 'ok', text: '', plan: await resp.json() });
      else
        setState({ kind: 'err', text: `Couldn’t confirm your plan: ${await resp.text()}` });
    } catch (err) {
      setState({ kind: 'err', text: `Couldn’t confirm your plan: ${err.message}` });
    }
  };

  const start = state.plan ? dayjs(state.plan.startDay) : null;

  return <main className="cancel">
    <header className="masthead">
      <h1>{state.kind === 'ok' ? 'You’re signed up' : 'Confirm your plan'}</h1>
      <p className="lede">
        {state.kind === 'ok'
          ? (startsLater(start)
            ? <>Your readings start on {start.format('D MMMM YYYY')} and will be sent to <b>{state.plan.email}</b>.</>
            : <>Each day&rsquo;s readings will be sent to <b>{state.plan.email}</b>.</>)
          : <>Confirm your email address to start receiving each day&rsquo;s readings.</>}
      </p>
    </header>
    {state.kind !== 'ok' &&
      <Button type="primary" size="large" loading={state.kind === 'busy'} onClick={confirm}>
        Confirm my plan
      </Button>}
    <p className={`status status-${state.kind}`} role="status">{state.text}</p>
    <p className="cancel-back"><a href={window.location.pathname}>Back to the reading plan</a></p>
  </main>
}

function App() {
  const dark = usePrefersDark();
  const palette = dark ? palettes.dark : palettes.light;
  const params = new URLSearchParams(window.location.search);
  const cancelEmail = params.get('cancel');
  const confirmToken = params.get('confirm');

  return <ConfigProvider theme={{
    algorithm: dark ? antdTheme.darkAlgorithm : antdTheme.defaultAlgorithm,
    token: {
      colorPrimary: palette.accent,
      colorLink: palette.link,
      colorBgContainer: palette.leaf,
      colorBgElevated: palette.leaf,
      colorText: palette.ink,
      colorTextPlaceholder: palette.soft,
      colorBorder: palette.border,
      colorError: palette.bad,
      borderRadius: 3,
      fontFamily: fontText,
      fontSize: 17,
      controlHeightLG: 50,
    },
    components: {
      Button: { primaryShadow: 'none' },
    },
  }}>
    <div className="page">
      {confirmToken ? <Confirm token={confirmToken}/>
        : cancelEmail ? <Cancel email={cancelEmail}/>
        : <Plan/>}

      <footer className="colophon">
        Readings follow Robert Murray M&rsquo;Cheyne&rsquo;s calendar.
      </footer>
    </div>
  </ConfigProvider>
}

export default App;
