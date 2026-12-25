-- photos for the topics (AI made, see the caption in the topic); only where there is none yet
update civic_items set image_url = '/assets/topics/ai-' || id || '.jpg'
where kind = 'news' and image_url is null and id in (2948, 2947, 2930, 2934, 2933, 2932, 6505, 6507);
