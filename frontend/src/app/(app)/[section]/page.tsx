import { notFound } from 'next/navigation';

const SECTIONS: Record<string, { title: string; text: string }> = {
  settings: { title: 'Settings', text: 'Account and server settings will appear here.' },
};

export default async function SectionPage({ params }: { params: Promise<{ section: string }> }) {
  const { section } = await params;
  const info = Object.hasOwn(SECTIONS, section) ? SECTIONS[section] : undefined;
  if (!info) notFound();

  return (
    <>
      <header className="page-head">
        <h1>{info.title}</h1>
      </header>
      <section className="panel">
        <p className="empty">{info.text} This area is not available in the current release.</p>
      </section>
    </>
  );
}
